// Package mcp runs brokered MCP servers: programs of this computer over standard
// input and output, and remote ones over HTTP.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// callTimeout bounds a call that brings no deadline.
const callTimeout = 30 * time.Second

// errNoAnswer reports a request that may have reached the server, whose answer
// did not come or cannot be read.
var errNoAnswer = errors.New("the answer of the MCP server was lost")

// Runner maintains a server per task and catalog entry.
type Runner struct {
	// Secrets returns the value of a secret that the hub keeps.
	Secrets process.Secrets

	mu      sync.Mutex
	servers map[string]*server
}

// connection is how messages reach a server.
type connection interface {
	call(ctx context.Context, method string, params, result any) error
	notify(ctx context.Context, method string) error
	// stop ends the connection, and wait returns once nothing of it is left.
	stop()
	wait()
}

type server struct {
	connection
	mu    sync.Mutex
	tools []tools.Info
	// stopped is set when a failed call drops the server, so a call that waited
	// for s.mu starts a fresh one. Close leaves it unset: the task has ended.
	stopped atomic.Bool
}

// Run starts the server lazily and calls one exposed tool.
func (r *Runner) Run(ctx context.Context, task string, def workflows.Tool, tool string, input json.RawMessage) ([]byte, bool, error) {
	if !slices.Contains(def.Expose, tool) {
		return nil, false, errors.New("tool is not exposed")
	}
	var result json.RawMessage
	err := r.use(ctx, task, def, func(ctx context.Context, s *server) error {
		err := s.call(ctx, "tools/call", map[string]any{"name": tool, "arguments": input}, &result)
		if errors.Is(err, errNoAnswer) {
			err = fmt.Errorf("%w: %w", tools.ErrUncertain, err)
		}
		return err
	})
	return result, false, err
}

// Describe returns what the server says of its exposed tools.
func (r *Runner) Describe(ctx context.Context, task string, def workflows.Tool) ([]tools.Info, error) {
	var infos []tools.Info
	err := r.use(ctx, task, def, func(_ context.Context, s *server) error {
		infos = slices.DeleteFunc(slices.Clone(s.tools), func(info tools.Info) bool { return !slices.Contains(def.Expose, info.Name) })
		return nil
	})
	return infos, err
}

// use runs do with the server of a task, which it starts the first time. A
// server that fails is dropped, and the next call starts it again.
func (r *Runner) use(ctx context.Context, task string, def workflows.Tool, do func(context.Context, *server) error) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, callTimeout)
		defer cancel()
	}
	r.mu.Lock()
	if r.servers == nil {
		r.servers = make(map[string]*server)
	}
	key := task + "\x00" + def.Name
	s := r.servers[key]
	if s == nil {
		conn, err := connect(def, r.Secrets)
		if err != nil {
			r.mu.Unlock()
			return err
		}
		s = &server{connection: conn}
		r.servers[key] = s
		s.mu.Lock()
		r.mu.Unlock()
		if err = s.start(ctx, def); err != nil {
			s.mu.Unlock()
			r.remove(key, s)
			return err
		}
	} else {
		r.mu.Unlock()
		s.mu.Lock()
		if s.stopped.Load() {
			s.mu.Unlock()
			return r.use(ctx, task, def, do)
		}
	}
	defer s.mu.Unlock()
	if err := do(ctx, s); err != nil {
		r.remove(key, s)
		return err
	}
	return nil
}

// Probe connects to a server that need not be published, and lists its tools.
func Probe(ctx context.Context, def workflows.Tool, secrets process.Secrets) ([]tools.Info, error) {
	conn, err := connect(def, secrets)
	if err != nil {
		return nil, err
	}
	s := &server{connection: conn}
	defer s.wait()
	defer s.stop()
	def.Expose = nil
	if err := s.start(ctx, def); err != nil {
		return nil, err
	}
	return s.tools, nil
}

func connect(def workflows.Tool, secrets process.Secrets) (connection, error) {
	if def.URL != "" {
		credential, err := process.ResolveRef(def.Credential, secrets)
		if err != nil {
			return nil, err
		}
		return newRemote(def.URL, credential), nil
	}
	env, withheld, err := process.ResolveEnv(def.Env, secrets)
	if err != nil {
		return nil, err
	}
	if len(withheld) > 0 {
		log.Printf("MCP server %s: withheld reserved environment %s", def.Name, strings.Join(withheld, ", "))
	}
	return startStdio(append([]string{def.Command}, def.Args...), env), nil
}

// maxPages bounds the pages of a list of tools.
const maxPages = 20

func (s *server) start(ctx context.Context, def workflows.Tool) error {
	var init json.RawMessage
	if err := s.call(ctx, "initialize", map[string]any{"protocolVersion": def.ProtocolVersion, "capabilities": map[string]any{}, "clientInfo": map[string]string{"name": "goworker", "version": "1"}}, &init); err != nil {
		return err
	}
	if err := s.notify(ctx, "notifications/initialized"); err != nil {
		return err
	}
	params := map[string]any{}
	for range maxPages {
		var list struct {
			Tools []struct {
				Name        string         `json:"name"`
				Description string         `json:"description"`
				InputSchema map[string]any `json:"inputSchema"`
				Annotations struct {
					ReadOnly bool `json:"readOnlyHint"`
				} `json:"annotations"`
			} `json:"tools"`
			Next string `json:"nextCursor"`
		}
		if err := s.call(ctx, "tools/list", params, &list); err != nil {
			return err
		}
		for _, t := range list.Tools {
			s.tools = append(s.tools, tools.Info{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema, ReadOnly: t.Annotations.ReadOnly})
		}
		if list.Next == "" {
			break
		}
		params["cursor"] = list.Next
	}
	for _, name := range def.Expose {
		if !slices.ContainsFunc(s.tools, func(info tools.Info) bool { return info.Name == name }) {
			return fmt.Errorf("exposed tool %s is missing", name)
		}
	}
	return nil
}

func (r *Runner) remove(key string, s *server) {
	r.mu.Lock()
	if r.servers[key] == s {
		delete(r.servers, key)
	}
	r.mu.Unlock()
	s.stopped.Store(true)
	s.stop()
}

// Close stops all server processes belonging to a task.
func (r *Runner) Close(task string) {
	r.mu.Lock()
	var all []*server
	for key, s := range r.servers {
		if strings.HasPrefix(key, task+"\x00") {
			delete(r.servers, key)
			all = append(all, s)
		}
	}
	r.mu.Unlock()
	for _, s := range all {
		s.stop()
		s.wait()
	}
}
