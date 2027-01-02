// Package hub puts the use cases of the daemon together and dispatches its tasks.
package hub

import (
	"context"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/access"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/actions"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/approval"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/autonomy"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/budget"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/catalogs"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/control"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/coordination"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/delivery"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/members"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/models"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/output"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/guard"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/intake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/providers"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/reading"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/retention"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/sessions"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/signals"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/slots"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/toolbox"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/triggering"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/github"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/mail"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// Deps supplies the ports and paths used by the hub.
type Deps struct {
	ProviderProbes map[string]func(context.Context) agents.Connection
	LimitReaders   map[string]agents.LimitReader
	ModelReaders   map[string]agents.ModelReader
	ProbeContext   context.Context
	BrokerFactory  sessions.BrokerFactory
	NewBroker      func(workflows.Catalog, tools.Auditor) *tools.Broker // For factories that need no attempt identity.
	Store          storage.Store
	Workspace      workspaces.Workspace
	NewAgent       agents.Factory
	Specs          manifest.Adapters
	StateDir       string
	ArtifactsDir   string
	SocketPath     string
	Now            func() time.Time
	GitHubAPI      github.API // Reads GitHub for github triggers.
	PullRequests   workspaces.PullRequests
	OpenMail       mail.Opener // Opens the folder of mail triggers.
	// ProbeTool connects a tool that need not be published.
	ProbeTool access.ToolProbe
	// Workshop runs the tools made of code.
	Workshop tools.Workshop
	// Uncertain says that a process of the previous daemon may still run, so
	// the tasks it left wait for a person instead of going on.
	Uncertain bool
	// FreeSpace reads the free bytes of the disk of a path. Without it, or when
	// it fails, work starts whatever the room left.
	FreeSpace func(path string) (uint64, error)
}

// Hub is every use case of a state directory. Each embedded module answers its
// own, and gets from New only the ports and the modules that it needs. The Hub
// itself publishes configurations and dispatches tasks.
type Hub struct {
	*access.Access
	*approval.Approvals
	*autonomy.Switch
	*budget.Budgets
	*catalogs.Catalogs
	*control.Control
	*coordination.Coordinator
	*delivery.Deliverer
	*evidence.History
	*execution.Runner
	*intake.Intake
	*members.Assigner
	*providers.Monitor
	*reading.Reader
	*sessions.Sessions
	*toolbox.Toolbox
	*triggering.Poller

	db        storage.Store
	files     statedir.Dir
	now       func() time.Time
	specs     manifest.Adapters
	notify    *signals.Notifier
	policy    *sync.Mutex
	pruner    *retention.Pruner
	uncertain bool // see Deps.Uncertain
	freeSpace func(string) (uint64, error)
	caches    *retention.BuildCaches
	// Only the dispatcher uses these two.
	cleanedForSpace time.Time
	lacksSpace      bool
	stopping        context.Context
	stop            context.CancelFunc // ends the deliveries and streams of requests
	runOnce         sync.Once
	ready           chan struct{}
	// MaintenanceEvery is the time between two maintenance passes of the dispatcher.
	MaintenanceEvery time.Duration
}

// New builds a Hub. ArtifactsDir defaults to the artifacts subdirectory of
// StateDir, and Now defaults to the system clock.
func New(deps Deps) *Hub {
	if deps.SocketPath == "" && deps.StateDir != "" {
		deps.SocketPath = client.SocketPath(deps.StateDir)
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.BrokerFactory == nil && deps.NewBroker != nil {
		deps.BrokerFactory = func(c workflows.Catalog, a tools.Auditor, _ tasks.Task) *tools.Broker { return deps.NewBroker(c, a) }
	}
	db, ws, now := deps.Store, deps.Workspace, deps.Now
	h := &Hub{
		db: db, files: statedir.New(deps.StateDir, deps.ArtifactsDir), now: now, specs: deps.Specs, uncertain: deps.Uncertain,
		freeSpace: deps.FreeSpace,
		notify:    signals.NewNotifier(), policy: new(sync.Mutex), ready: make(chan struct{}), MaintenanceEvery: time.Second,
	}
	h.stopping, h.stop = context.WithCancel(context.Background())
	feed, checkSlots, git := new(signals.Feed), new(slots.Pool), new(sync.Mutex)

	h.Catalogs = &catalogs.Catalogs{Store: db, Specs: deps.Specs}
	h.Switch = &autonomy.Switch{Store: db, Notify: h.notify}
	h.History = &evidence.History{Store: db}
	h.Access = &access.Access{Store: db, Files: h.files, Now: now, PolicyLock: h.policy, ProbeTool: deps.ProbeTool}
	h.Toolbox = &toolbox.Toolbox{Files: h.files, Catalogs: h.Catalogs, Workshop: deps.Workshop}
	h.Budgets = &budget.Budgets{Store: db, Now: now, Catalogs: h.Catalogs}
	h.Monitor = &providers.Monitor{Store: db, Now: now, Probes: deps.ProviderProbes, LimitReaders: deps.LimitReaders, ModelReaders: deps.ModelReaders, ProbeContext: deps.ProbeContext, Catalogs: h.Catalogs}
	h.Intake = &intake.Intake{Store: db, Workspaces: ws, Notify: h.notify, Catalogs: h.Catalogs, Switch: h.Switch, AdmissionLock: &h.Admission, PolicyLock: h.policy}
	h.Sessions = sessions.New(db, deps.BrokerFactory, h.Catalogs, h.Intake)
	h.Reader = &reading.Reader{
		Store: db, Workspaces: ws, Files: h.files, Now: now, Feed: feed, Catalogs: h.Catalogs, History: h.History, Stopping: h.stopping,
	}
	guarded := &guard.Guard{Store: db, Catalogs: h.Catalogs}
	h.Approvals = &approval.Approvals{
		Store: db, Workspaces: ws, Files: h.files, Notify: h.notify, Catalogs: h.Catalogs, Guard: guarded, Switch: h.Switch, History: h.History, PolicyLock: h.policy,
	}
	h.Deliverer = &delivery.Deliverer{
		Store: db, Workspaces: ws, Files: h.files, NewAgent: deps.NewAgent, Catalogs: h.Catalogs, Guard: guarded, Switch: h.Switch,
		CheckSlots: checkSlots, GitLock: git, Stopping: h.stopping, RetryEvery: h.MaintenanceEvery,
	}
	h.Admit = h.Submit
	h.Control = &control.Control{
		Store: db, Workspaces: ws, Files: h.files, Notify: h.notify, Catalogs: h.Catalogs, Monitor: h.Monitor, Deliverer: h.Deliverer, History: h.History, GitLock: git, PolicyLock: h.policy, AdmissionLock: &h.Admission,
	}
	h.Coordinator = &coordination.Coordinator{Store: db, Now: now, Notify: h.notify, Catalogs: h.Catalogs, Switch: h.Switch, Deliverer: h.Deliverer}
	h.Poller = &triggering.Poller{
		Store: db, Workspaces: ws, Files: h.files, Specs: deps.Specs, Now: now, GitHubAPI: deps.GitHubAPI, OpenMail: deps.OpenMail,
		Catalogs: h.Catalogs, Deliverer: h.Deliverer, Intake: h.Intake, Switch: h.Switch, PolicyLock: h.policy,
	}
	recorder := &output.Recorder{Store: db}
	h.Assigner = &members.Assigner{Store: db, Now: now, Guard: guarded, Recorder: recorder, Monitor: h.Monitor}
	h.Runner = &execution.Runner{
		Store: db, Workspaces: ws, Files: h.files, Now: now, NewAgent: deps.NewAgent, SocketPath: deps.SocketPath, Probes: deps.ProviderProbes, Notify: h.notify,
		Access: h.Access, Approvals: h.Approvals, Assigner: h.Assigner, Budgets: h.Budgets, Catalogs: h.Catalogs,
		Chooser:     &models.Chooser{Store: db, Now: now, Recorder: recorder, Monitor: h.Monitor},
		Coordinator: h.Coordinator, Intake: h.Intake, Deliverer: h.Deliverer, Guard: guarded, History: h.History, Monitor: h.Monitor, Recorder: recorder,
		Sessions: h.Sessions, Switch: h.Switch, CheckSlots: checkSlots, GitLock: git,
		Actions: &actions.Actions{Deliverer: h.Deliverer, Workspaces: ws, PullRequests: deps.PullRequests},
	}
	h.caches = &retention.BuildCaches{Files: h.files, Limits: h.retentionLimits, Off: deps.Uncertain}
	h.Runner.Caches = h.caches
	h.Deliverer.Caches = h.caches
	h.pruner = &retention.Pruner{Files: h.files, Store: db, Now: now, Limits: h.retentionLimits, Caches: h.caches}

	if db != nil {
		if clock, ok := db.(interface{ SetClock(func() time.Time) }); ok {
			clock.SetClock(now)
		}
		if scoped, ok := db.(interface{ SetScopedCommitNotifier(func([]string)) }); ok {
			scoped.SetScopedCommitNotifier(feed.SignalTasks)
		} else {
			db.SetCommitNotifier(feed.Signal)
		}
	}
	return h
}
