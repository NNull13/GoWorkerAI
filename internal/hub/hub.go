// Package hub coordinates task admission, approvals, and execution.
package hub

import (
	"context"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/retention"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/slots"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// Deps supplies the ports and paths used by the hub.
type Deps struct {
	ProviderProbes map[string]func(context.Context) agents.Connection
	ProbeContext   context.Context
	BrokerFactory  BrokerFactory
	NewBroker      func(workflows.Catalog, tools.Auditor) *tools.Broker // For factories that need no attempt identity.
	Store          storage.Store
	Workspace      workspaces.Workspace
	NewAgent       agents.Factory
	Specs          manifest.Adapters
	StateDir       string
	ArtifactsDir   string
	SocketPath     string
	Now            func() time.Time
	GitHubAPI      triggers.GitHubAPI  // Reads GitHub for github triggers.
	OpenMail       triggers.MailOpener // Opens the folder of mail triggers.
	// ProbeTool connects a tool that need not be published.
	ProbeTool ToolProbe
	// Uncertain says that a process of the previous daemon may still run, so
	// the tasks it left wait for a person instead of going on.
	Uncertain bool
}

// Hub owns the use cases and the task dispatcher for a state directory.
type Hub struct {
	providerMu     sync.Mutex
	providerProbes map[string]func(context.Context) agents.Connection
	probeContext   context.Context
	providerCache  ProviderReport
	providerFlight chan struct{}
	sessionsMu     sync.Mutex
	sessions       map[[32]byte]*attemptBroker
	brokers        map[string]*attemptBroker
	newBroker      BrokerFactory
	db             storage.Store
	ws             workspaces.Workspace
	newAgent       agents.Factory
	specs          manifest.Adapters
	uncertain      bool // see Deps.Uncertain
	files          statedir.Dir
	socketPath     string
	now            func() time.Time
	githubAPI      triggers.GitHubAPI
	openMail       triggers.MailOpener
	probeTool      ToolProbe
	polls          triggerPolls
	sourceReads    chan struct{}
	catalogs       catalogMemo
	notify         notifier
	feed           Feed
	members        slots.Members
	checkSlots     slots.Pool
	// deliveries lets one delivery at a time into the branches of a repository.
	deliveries slots.Pool
	// pending holds the roots with an automatic delivery still ahead.
	pending pendingDeliveries
	// stopping ends when Run stops, and with it the deliveries of API requests.
	stopping context.Context
	stop     context.CancelFunc
	// background tracks automatic deliveries, which outlive their attempt.
	background  sync.WaitGroup
	modelQuotas modelQuotas
	turns       adapterTurns
	policy      sync.Mutex
	recovery    sync.Mutex
	gitMu       sync.Mutex
	// autonomy keeps an automatic decision and the kill switch apart.
	autonomy sync.RWMutex
	// gates is read-locked while a gate opens and takes its automatic decision.
	gates sync.RWMutex
	// admission keeps a submission from landing between the budget check of
	// the queued tasks and the claim of one.
	admission sync.Mutex
	// budgetNoted holds the held budgets already audited. Only the
	// dispatcher uses it.
	budgetNoted map[string]bool
	pruner      *retention.Pruner
	runOnce     sync.Once
	ready       chan struct{}
	// maintenanceEvery is the interval between maintenance passes of schedule.
	maintenanceEvery time.Duration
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
	factory := deps.BrokerFactory
	if factory == nil && deps.NewBroker != nil {
		factory = func(c workflows.Catalog, a tools.Auditor, _ tasks.Task) *tools.Broker { return deps.NewBroker(c, a) }
	}
	h := &Hub{
		providerProbes: deps.ProviderProbes, probeContext: deps.ProbeContext,
		newBroker: factory, db: deps.Store, ws: deps.Workspace, newAgent: deps.NewAgent, specs: deps.Specs, uncertain: deps.Uncertain,
		files: statedir.New(deps.StateDir, deps.ArtifactsDir), socketPath: deps.SocketPath, now: deps.Now, githubAPI: deps.GitHubAPI, openMail: deps.OpenMail, probeTool: deps.ProbeTool, sourceReads: make(chan struct{}, maxSourceReads),
		sessions: make(map[[32]byte]*attemptBroker), brokers: make(map[string]*attemptBroker),
		notify: notifier{wake: make(chan struct{}, 1)}, ready: make(chan struct{}),
		maintenanceEvery: time.Second,
	}
	h.pruner = &retention.Pruner{Files: h.files, Store: h.db, Now: h.now, Limits: h.retentionLimits}
	h.stopping, h.stop = context.WithCancel(context.Background())
	if h.db != nil {
		if clock, ok := h.db.(interface{ SetClock(func() time.Time) }); ok {
			clock.SetClock(h.now)
		}
		if scoped, ok := h.db.(interface{ SetScopedCommitNotifier(func([]string)) }); ok {
			scoped.SetScopedCommitNotifier(h.feed.signalTasks)
		} else {
			h.db.SetCommitNotifier(h.feed.signal)
		}
	}
	return h
}

// Status returns the durable dispatch state and active configuration.
func (h *Hub) Status(ctx context.Context) (storage.HubStatus, error) {
	return h.db.HubStatus(ctx)
}
