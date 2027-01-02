package main

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/NNull13/GoWorkerAI/v2/examples"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/antigravity"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/claude"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/codex"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/command"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/cli"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/access"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/sessions"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/disk"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools/code"
	hubtool "github.com/NNull13/GoWorkerAI/v2/internal/tools/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools/mail"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools/mcp"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools/script"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools/webhook"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/github/gh"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/mail/imap"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	gitworkspace "github.com/NNull13/GoWorkerAI/v2/internal/workspaces/git"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces/github"
)

// daemonDeps is the composition root: it picks the adapters the daemon runs on.
func daemonDeps(stateDir string) serveDeps {
	registry := newRegistry()
	files := statedir.New(stateDir, "")
	workshop := code.New(files.Tools(), (&access.Access{Files: files}).Secret)
	return serveDeps{
		Dir: stateDir,
		LimitReaders: map[string]agents.LimitReader{
			"codex":       func(ctx context.Context) (agents.Limits, error) { return codex.Limits(ctx, "codex") },
			"claude":      func(ctx context.Context) (agents.Limits, error) { return claude.Limits(ctx, "claude") },
			"antigravity": func(ctx context.Context) (agents.Limits, error) { return antigravity.Limits(ctx, "agy") },
		},
		ModelReaders: map[string]agents.ModelReader{
			"codex":       func(ctx context.Context) ([]agents.Model, error) { return codex.Models(ctx, "codex") },
			"claude":      func(ctx context.Context) ([]agents.Model, error) { return claude.Models(ctx, "claude") },
			"antigravity": func(ctx context.Context) ([]agents.Model, error) { return antigravity.Models(ctx, "agy") },
		},
		ProviderProbes: map[string]func(context.Context) agents.Connection{"codex": codex.Connection, "claude": claude.Connection, "antigravity": antigravity.Connection},
		NewBrokerForHub: func(getHub func() *hub.Hub) sessions.BrokerFactory {
			return func(c workflows.Catalog, a tools.Auditor, task tasks.Task) *tools.Broker {
				secrets := func(name string) (string, error) { return getHub().Secret(name) }
				return tools.New(c, map[string]tools.Runner{
					"hub":     hubtool.Runner{Tasks: hubTasks{getHub: getHub, taskID: task.ID, attemptID: task.AttemptID}},
					"mcp":     &mcp.Runner{Secrets: secrets},
					"mail":    &mail.Runner{Secrets: secrets},
					"webhook": &webhook.Runner{Secrets: secrets},
					"code":    &code.Runner{Workshop: workshop},
					"script":  script.Runner{Secrets: secrets},
				}, a)
			}
		},
		OpenStore: func(path string) (daemonStore, error) {
			store, err := sqlite.Open(path)
			if err != nil {
				return nil, err
			}
			return store, nil
		},
		Workspace:    gitworkspace.New(),
		GitHubAPI:    gh.Read,
		PullRequests: github.PullRequests{},
		OpenMail:     imap.Opener(nil),
		ProbeTool:    probeTool,
		Workshop:     workshop,
		NewAgent:     registry.New,
		Specs:        manifestAdapters(),
		FreeSpace:    disk.Free,
	}
}

// probeTool connects a tool that need not be published and lists what it offers.
func probeTool(ctx context.Context, def workflows.Tool, secrets process.Secrets) ([]tools.Info, error) {
	switch def.Kind {
	case "mail":
		return nil, (&mail.Runner{Secrets: secrets}).Check(ctx, def)
	case "webhook":
		return nil, (&webhook.Runner{Secrets: secrets}).Check(ctx, def)
	default:
		return mcp.Probe(ctx, def, secrets)
	}
}

// newRegistry lists every agent the program can run. It is the only agent
// list: adding an agent CLI means adding a package under internal/agents and
// one entry here.
func newRegistry() *agents.Registry {
	return agents.NewRegistry(
		agents.Entry{
			Spec: agents.Spec{Name: agents.Fake, Manifest: true, StepContinuation: true},
			New:  func(agents.Options) (agents.Agent, error) { return fake.New(fake.Config{}), nil },
		},
		agents.Entry{
			Spec: agents.Spec{Name: agents.Command},
			New: func(o agents.Options) (agents.Agent, error) {
				if o.Executable != "" {
					return nil, errors.New("command: uses only Argv; Executable must be empty")
				}
				return command.New(o.Argv)
			},
		},
		agents.Entry{
			Spec: agents.Spec{
				Name:              agents.Codex,
				Manifest:          true,
				StepContinuation:  true,
				Policies:          codex.Policies(),
				ValidModel:        codex.ValidModel,
				AcceptsExecutable: true,
			},
			New: func(o agents.Options) (agents.Agent, error) {
				if len(o.Argv) > 0 {
					return nil, errors.New("codex: argv is fixed; Argv must be empty")
				}
				return codex.New(o.Executable)
			},
			Version: codex.Version,
		},
		agents.Entry{
			Spec: agents.Spec{
				Name:              claude.Name,
				Manifest:          true,
				MaxTurns:          true,
				StepContinuation:  true,
				Policies:          claude.Policies(),
				ValidModel:        claude.ValidModel,
				AcceptsExecutable: true,
			},
			New: func(o agents.Options) (agents.Agent, error) {
				if len(o.Argv) > 0 {
					return nil, errors.New("claude: argv is fixed; Argv must be empty")
				}
				return claude.New(o.Executable)
			},
			Version: claude.Version,
		},
		agents.Entry{Spec: agents.Spec{Name: antigravity.Name, Manifest: true, StepContinuation: true, Policies: antigravity.Policies(), ValidModel: antigravity.ValidModel, AcceptsExecutable: true}, New: func(o agents.Options) (agents.Agent, error) {
			if len(o.Argv) > 0 {
				return nil, errors.New("antigravity: argv is fixed; Argv must be empty")
			}
			return antigravity.New(o.Executable)
		}, Version: antigravity.Version},
	)
}

// manifestAdapters converts the agents manifests may name to the form that
// manifest validation expects.
func manifestAdapters() manifest.Adapters {
	var out manifest.Adapters
	for _, s := range newRegistry().Specs() {
		out = append(out, manifest.Adapter{
			MaxTurns:          s.MaxTurns,
			StepContinuation:  s.StepContinuation,
			Name:              s.Name,
			Policies:          s.Policies,
			ValidModel:        s.ValidModel,
			AcceptsExecutable: s.AcceptsExecutable,
		})
	}
	return out
}

// cliDeps wires concrete agent metadata and doctor probes into internal/cli.
func cliDeps() cli.Deps {
	return cli.Deps{
		Registry:  newRegistry(),
		Adapters:  manifestAdapters(),
		Templates: examples.Manifests,
		Auth: map[string]func(ctx context.Context, executable string) string{
			agents.Codex: codexAuth,
			claude.Name:  claudeAuth,
		},
		Flags: map[string]func(access string, network bool) ([]string, error){
			agents.Codex:     codex.Flags,
			claude.Name:      claude.Flags,
			antigravity.Name: antigravity.Flags,
		},
		Warnings: map[string]string{
			antigravity.Name: "Sandbox permits reading keychain files; Antigravity CLI state is shared across runs",
		},
	}
}

// codexAuth reports the login state without spending tokens. A failed probe
// is not a failed doctor run: the state is "unknown" with the reason.
func codexAuth(ctx context.Context, executable string) string {
	state, err := codex.Auth(ctx, executable)
	if err != nil {
		return "unknown (" + err.Error() + ")"
	}
	return state
}

// claudeAuth reports the sign-in state of the Claude CLI without the account.
// A failed probe is not a failed doctor run: the state is "unknown" with the
// reason.
func claudeAuth(ctx context.Context, executable string) string {
	state, err := claude.AuthStatus(ctx, executable)
	if err != nil {
		return "unknown (" + err.Error() + ")"
	}
	return state
}

// hubTasks adapts the hub's agent task operations to internal/tools/hub.Tasks.
type hubTasks struct {
	getHub            func() *hub.Hub
	taskID, attemptID string
}

func (t hubTasks) session() (*hub.Hub, sessions.AgentSession, error) {
	h := t.getHub()
	if h == nil {
		return nil, sessions.AgentSession{}, errors.New("hub unavailable")
	}
	sess, ok := h.AgentSessionForAttempt(t.taskID, t.attemptID)
	if !ok {
		return nil, sessions.AgentSession{}, errors.New("no active agent session")
	}
	return h, sess, nil
}

func (t hubTasks) Submit(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	h, sess, err := t.session()
	if err != nil {
		return nil, err
	}
	var req struct {
		Workflow   string          `json:"workflow"`
		Project    string          `json:"project"`
		Inputs     json.RawMessage `json:"inputs"`
		BaseTask   string          `json:"base_task"`
		Acceptance string          `json:"acceptance"`
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return nil, err
	}
	task, err := h.AgentSubmitTask(ctx, sess, sessions.AgentLaunch(req))
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{
		"id":           task.ID,
		"workflow":     task.Workflow,
		"project":      task.Project,
		"status":       string(task.Status),
		"step":         task.Step,
		"source":       "agent/" + sess.TaskID,
		"parent_id":    task.ParentID,
		"deduplicated": task.Deduplicated,
	})
}

func (t hubTasks) Status(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	h, sess, err := t.session()
	if err != nil {
		return nil, err
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return nil, err
	}
	task, source, err := h.AgentTaskStatus(ctx, sess, req.ID)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{
		"id":       task.ID,
		"workflow": task.WorkflowTitle(),
		"project":  task.Project,
		"status":   string(task.Status),
		"step":     task.Step,
		"source":   source,
	})
}

func (t hubTasks) Note(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	h, sess, err := t.session()
	if err != nil {
		return nil, err
	}
	var req struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return nil, err
	}
	if err := h.AgentAddNote(ctx, sess, req.Text); err != nil {
		return nil, err
	}
	return json.RawMessage(`{"accepted":true}`), nil
}
