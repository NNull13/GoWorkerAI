package members_test

import (
	"context"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/models"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Ada did the step and has no quota. Bob can take it over unless a case says why not.
func TestRelief(t *testing.T) {
	now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	type setup struct {
		cfg      *workflows.Catalog
		steps    []workflows.Step
		quotas   []storage.ProviderQuota
		reviewed string // who ran the step after the work
		index    int
	}
	profile := func(s *setup, name string, change func(*workflows.Profile)) {
		p := s.cfg.Profiles[name]
		change(&p)
		s.cfg.Profiles[name] = p
	}
	tests := []struct {
		name   string
		change func(*setup)
		want   bool
	}{
		{"same permissions", func(*setup) {}, true},
		{"the first one has quota", func(s *setup) { s.quotas = nil }, false},
		{"the other one has no quota either", func(s *setup) {
			s.quotas = append(s.quotas, storage.ProviderQuota{Provider: "claude", RenewsAt: now.Add(time.Hour), Reason: "provider_limit"})
		}, false},
		{"runs commands and the first one could not", func(s *setup) {
			profile(s, "impl-b", func(p *workflows.Profile) { p.Access = workflows.AccessEditAndRun })
		}, true},
		{"only edits and the first one also ran commands", func(s *setup) {
			profile(s, "impl-a", func(p *workflows.Profile) { p.Access = workflows.AccessEditAndRun })
		}, true},
		{"cannot edit", func(s *setup) {
			profile(s, "impl-b", func(p *workflows.Profile) { p.Access = workflows.AccessReadOnly })
		}, false},
		{"reaches the network and the first one could not", func(s *setup) {
			profile(s, "impl-b", func(p *workflows.Profile) { p.Network = true })
		}, true},
		{"has a tool that the first one lacks", func(s *setup) {
			profile(s, "impl-a", func(p *workflows.Profile) { p.Tools = []string{"docs.read"} })
			profile(s, "impl-b", func(p *workflows.Profile) { p.Tools = []string{"docs.read", "docs.write"} })
		}, true},
		{"reviewed the work with a rework", func(s *setup) {
			s.steps[1].Rework, s.reviewed = &workflows.Rework{Step: "implement"}, "bob"
		}, false},
		{"judged the work for an approval", func(s *setup) {
			s.steps[2].Judge, s.reviewed = "review", "bob"
		}, false},
		{"did another step that is no review", func(s *setup) { s.reviewed = "bob" }, true},
		{"a branch has reviewers of the same role", func(s *setup) {
			s.steps = append(s.steps, workflows.Step{ID: "angles", Kind: workflows.StepParallel, Parallel: []workflows.ParallelBranch{
				{Name: "a", Steps: []workflows.Step{{ID: "look", Kind: workflows.StepAgent, Role: "implementer", Rework: &workflows.Rework{Step: "look"}}}}}})
		}, false},
		{"wrote the work under review", func(s *setup) {
			s.steps[0].Role, s.steps[1].Role = "implementer", "implementer"
			s.steps[1].Rework, s.index = &workflows.Rework{Step: "implement"}, 1
		}, false},
		{"coordinator", func(s *setup) { s.steps[0].Wake = new(workflows.Wake) }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := hubtest.RoleCatalog()
			profileB := cfg.Profiles["impl-b"]
			profileB.Adapter = "claude"
			cfg.Profiles["impl-b"] = profileB
			s := &setup{cfg: &cfg, quotas: []storage.ProviderQuota{{Provider: "fake", RenewsAt: now.Add(time.Hour), Reason: "provider_limit"}},
				steps: []workflows.Step{
					{ID: "implement", Kind: workflows.StepAgent, Role: "implementer"},
					{ID: "review", Kind: workflows.StepAgent, Role: "implementer"},
					{ID: "gate", Kind: workflows.StepApproval},
				}}
			tt.change(s)
			log := []tasks.Event{{Kind: tasks.MemberAssigned, Step: s.index, Data: []byte(`{"member":"ada"}`)}}
			if s.index == 1 {
				log = append(log, tasks.Event{Kind: tasks.MemberAssigned, Step: 0, Data: []byte(`{"member":"bob"}`)})
			}
			if s.reviewed != "" {
				log = append(log, tasks.Event{Kind: tasks.MemberAssigned, Step: 1, Data: []byte(`{"member":"` + s.reviewed + `"}`)})
			}
			db := assignedStore{Store: &hubtest.QuotaStore{Store: hubtest.OpenStore(t), Rows: s.quotas}, log: log}
			assigner := hub.New(hub.Deps{Store: db, Now: func() time.Time { return now }}).Assigner
			run, err := assigner.NewRun(t.Context(), tasks.Task{ID: "t"}, *s.cfg, workflows.Workflow{Steps: s.steps}, nil, &models.Run{})
			if err != nil {
				t.Fatal(err)
			}
			free, _ := run.Relief(t.Context(), s.steps[s.index], s.index)
			if got := len(free) == 1 && free[0].Name == "bob"; got != tt.want || len(free) > 1 {
				t.Fatalf("relief = %+v, want bob = %t", free, tt.want)
			}
		})
	}
}

// assignedStore answers with fixed member assignments.
type assignedStore struct {
	storage.Store
	log []tasks.Event
}

func (s assignedStore) Events(context.Context, string, ...tasks.EventKind) ([]tasks.Event, error) {
	return s.log, nil
}

func TestReliefSkipsWhoIsSignedOut(t *testing.T) {
	for _, tt := range []struct {
		auth agents.AuthState
		want int
	}{{agents.AuthSignedIn, 1}, {agents.AuthUnknown, 1}, {agents.AuthSignedOut, 0}} {
		t.Run(string(tt.auth), func(t *testing.T) {
			now := time.Now()
			cfg := hubtest.RoleCatalog()
			profile := cfg.Profiles["impl-b"]
			profile.Adapter = "claude"
			cfg.Profiles["impl-b"] = profile
			db := assignedStore{log: []tasks.Event{{Kind: tasks.MemberAssigned, Data: []byte(`{"member":"ada"}`)}},
				Store: &hubtest.QuotaStore{Store: hubtest.OpenStore(t), Rows: []storage.ProviderQuota{{Provider: "fake", RenewsAt: now.Add(time.Hour)}}}}
			assigner := hub.New(hub.Deps{Store: db, ProviderProbes: map[string]func(context.Context) agents.Connection{
				"claude": func(context.Context) agents.Connection { return agents.Connection{Installed: true, Auth: tt.auth} },
			}}).Assigner
			step := workflows.Step{ID: "implement", Kind: workflows.StepAgent, Role: "implementer"}
			run, err := assigner.NewRun(t.Context(), tasks.Task{ID: "t"}, cfg, workflows.Workflow{Steps: []workflows.Step{step}}, nil, &models.Run{})
			if err != nil {
				t.Fatal(err)
			}
			if free, _ := run.Relief(t.Context(), step, 0); len(free) != tt.want {
				t.Fatalf("relief = %+v, want %d", free, tt.want)
			}
		})
	}
}
