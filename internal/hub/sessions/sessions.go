// Package sessions is what a running agent reaches of the program: its tools, its
// notes and the tasks it launches.
package sessions

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/catalogs"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/intake"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Sessions holds the session of every running attempt.
type Sessions struct {
	Store     storage.Store
	NewBroker BrokerFactory
	Catalogs  *catalogs.Catalogs
	Intake    *intake.Intake
	mu        sync.Mutex
	sessions  map[[32]byte]*attemptBroker
	brokers   map[string]*attemptBroker
}

// New returns the sessions of a hub, none of them open.
func New(store storage.Store, newBroker BrokerFactory, configs *catalogs.Catalogs, admit *intake.Intake) *Sessions {
	return &Sessions{
		Store: store, NewBroker: newBroker, Catalogs: configs, Intake: admit,
		sessions: make(map[[32]byte]*attemptBroker), brokers: make(map[string]*attemptBroker),
	}
}

const (
	// AgentTokenFile is the per-attempt token file name inside the task artifacts directory.
	AgentTokenFile = "agent.token"
	// AgentFollowUpLimit is the number of child tasks an agent task may submit
	// when the task.submit definition does not set max_children.
	AgentFollowUpLimit = workflows.DefaultMaxChildren
	// MaxAgentNoteBytes is the maximum UTF-8 size of an agent note payload.
	MaxAgentNoteBytes = 4 << 10
)

// ErrFollowUpLimit reports that a task has already submitted its allowed follow-up tasks.
var ErrFollowUpLimit = storage.ErrFollowUpLimit

// AgentSession identifies the live attempt and profile behind an agent bearer token.
type AgentSession struct {
	TaskID     string
	AttemptID  string
	Profile    string
	Project    string
	invocation *agentInvocation
}

// AgentSession returns the live session matching token, or false when the token is unknown or revoked.
func (h *Sessions) AgentSession(token string) (AgentSession, bool) {
	if h == nil || token == "" {
		return AgentSession{}, false
	}
	sum := sha256.Sum256([]byte(token))
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessions[sum].liveSession()
}

// Start opens the session of an attempt and writes its token where the agent reads it.
// Call cleanup when the attempt ends.
func (h *Sessions) Start(task tasks.Task, artifactsDir string, catalog workflows.Catalog) (hash [32]byte, tokenFile string, cleanup func(), err error) {
	if err := os.MkdirAll(artifactsDir, 0o700); err != nil {
		return hash, "", nil, fmt.Errorf("create agent artifacts dir: %w", err)
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return hash, "", nil, fmt.Errorf("generate agent token: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	hash = sha256.Sum256([]byte(token))
	tokenFile = filepath.Join(artifactsDir, AgentTokenFile)
	// Remove any leftover file from a previous crashed daemon before creating exclusively.
	if err := os.Remove(tokenFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return hash, "", nil, fmt.Errorf("remove stale agent token file: %w", err)
	}
	file, err := os.OpenFile(tokenFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return hash, "", nil, fmt.Errorf("create agent token file: %w", err)
	}
	if _, err := file.WriteString(token); err != nil {
		_ = file.Close()
		_ = os.Remove(tokenFile)
		return hash, "", nil, fmt.Errorf("write agent token file: %w", err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(tokenFile)
		return hash, "", nil, fmt.Errorf("close agent token file: %w", err)
	}
	active := &attemptBroker{
		session:   AgentSession{TaskID: task.ID, AttemptID: task.AttemptID, Project: task.Project},
		tokenFile: tokenFile,
		catalog:   catalog,
	}
	if h.NewBroker != nil {
		active.broker = h.NewBroker(catalog, Auditor{Store: h.Store, Task: task}, task)
	}
	h.mu.Lock()
	h.sessions[hash] = active
	h.brokers[task.AttemptID] = active
	h.mu.Unlock()
	cleanup = func() {
		h.mu.Lock()
		delete(h.sessions, hash)
		if h.brokers[task.AttemptID] == active {
			delete(h.brokers, task.AttemptID)
		}
		invocation := active.session.invocation
		h.mu.Unlock()
		invocation.drain()
		_ = os.Remove(tokenFile)
		if active.broker != nil {
			active.broker.Close(task.ID)
		}
	}
	return hash, tokenFile, cleanup, nil
}

type agentInvocation struct {
	ctx        context.Context
	cancel     context.CancelFunc
	operations sync.WaitGroup
}

func (i *agentInvocation) drain() {
	if i != nil {
		i.cancel()
		i.operations.Wait()
	}
}

// BindProfile is owned by the worker. Revocation prevents further leases
// before cancellation and draining begin, including for repeated profile names.
func (h *Sessions) BindProfile(ctx context.Context, task tasks.Task, profile string) func() {
	h.mu.Lock()
	active := h.brokers[task.AttemptID]
	if active == nil || active.session.TaskID != task.ID {
		h.mu.Unlock()
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	invocation := &agentInvocation{ctx: ctx, cancel: cancel}
	active.session.Profile = profile
	active.session.invocation = invocation
	h.mu.Unlock()
	return func() {
		h.mu.Lock()
		active.session.Profile = ""
		active.session.invocation = nil
		h.mu.Unlock()
		invocation.drain()
	}
}

// TokenFile returns the path of the token of a running task, or none.
func (h *Sessions) TokenFile(task tasks.Task) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if active := h.brokers[task.AttemptID]; active != nil && active.session.TaskID == task.ID {
		return active.tokenFile
	}
	return ""
}

// AgentSessionForAttempt returns the profile currently running in the specified attempt.
func (h *Sessions) AgentSessionForAttempt(taskID, attemptID string) (AgentSession, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	session, ok := h.brokers[attemptID].liveSession()
	if !ok || session.TaskID != taskID {
		return AgentSession{}, false
	}
	return session, true
}

func (b *attemptBroker) liveSession() (AgentSession, bool) {
	if b == nil || b.session.invocation == nil || b.session.invocation.ctx.Err() != nil {
		return AgentSession{}, false
	}
	return b.session, true
}

func (h *Sessions) matchingAttempt(session AgentSession) *attemptBroker {
	active := h.brokers[session.AttemptID]
	if live, ok := active.liveSession(); ok && live == session {
		return active
	}
	return nil
}

// ErrAgentSession reports that the calling profile is no longer active.
var ErrAgentSession = errors.New("agent session is no longer active")

func (h *Sessions) agentOperation(ctx context.Context, session AgentSession) (context.Context, *attemptBroker, func(), error) {
	h.mu.Lock()
	active := h.matchingAttempt(session)
	if active == nil {
		h.mu.Unlock()
		return nil, nil, nil, ErrAgentSession
	}
	invocation := session.invocation
	invocation.operations.Add(1)
	h.mu.Unlock()
	opCtx, cancel := context.WithCancel(tasks.WithActor(ctx, tasks.Actor{Kind: tasks.ActorAgent, Name: session.TaskID}))
	stop := context.AfterFunc(invocation.ctx, cancel)
	if invocation.ctx.Err() != nil {
		cancel()
	}
	return opCtx, active, func() {
		stop()
		cancel()
		invocation.operations.Done()
	}, nil
}

func (h *Sessions) activeSessionCatalog(session AgentSession) (workflows.Catalog, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if active := h.matchingAttempt(session); active != nil {
		return active.catalog, nil
	}
	return workflows.Catalog{}, ErrAgentSession
}

// Preamble is prepended to agent step prompts in the instructions section.
func Preamble() string {
	return "GoWorkerAI gives you some tools. Use them only when the work needs them.\n" +
		"If your session has the `goworker` MCP server, call them there. Otherwise use the command: `goworker agent describe <tool>` shows the inputs of a tool, " +
		"`goworker agent call <tool> --json <json>` calls it, and `goworker agent help` lists the rest, such as `goworker agent note <text>`, which records a note on this task."
}
