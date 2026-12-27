package intake

import (
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestRefusedTargetNamesWhatTheCallerMayRead(t *testing.T) {
	t.Parallel()
	many := make([]string, 12)
	for i := range many {
		many[i] = "p" + string(rune('a'+i))
	}
	cfg := workflows.Catalog{
		Workflows: map[string]workflows.Workflow{
			"implement": {Projects: []string{"shop", "blog"}},
			"review":    {Projects: many},
			"lonely":    {},
		},
		Projects: map[string]workflows.Project{"shop": {}, "blog": {}, "docs": {}},
	}
	for _, tt := range []struct {
		name string
		req  storage.Request
		want string
	}{
		{"unknown workflow", storage.Request{Workflow: "nope", Project: "shop"}, `unknown workflow "nope"; workflows: implement, lonely, review`},
		{"unknown project", storage.Request{Workflow: "implement", Project: "nope"}, `unknown project "nope"; projects: blog, docs, shop`},
		{"project not allowed", storage.Request{Workflow: "implement", Project: "docs"}, `workflow "implement" is not allowed in project "docs"; projects it allows: blog, shop`},
		{"more than ten names", storage.Request{Workflow: "review", Project: "docs"}, `workflow "review" is not allowed in project "docs"; projects it allows: pa, pb, pc, pd, pe, pf, pg, ph, pi, pj and 2 more`},
		{"no project allowed", storage.Request{Workflow: "lonely", Project: "docs"}, `workflow "lonely" is not allowed in project "docs"; projects it allows: none`},
		{"agent", storage.Request{Workflow: "nope", Project: "shop", Source: "agent"}, "workflow or allowed project not found"},
		{"scoped token", storage.Request{Workflow: "implement", Project: "docs", Source: "token/bot"}, "workflow or allowed project not found"},
		{"trigger", storage.Request{Workflow: "implement", Project: "nope", Source: "trigger/intake"}, "workflow or allowed project not found"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := refusedTarget(cfg, tt.req); got.Error() != tt.want {
				t.Fatalf("refusedTarget = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRefusedTargetWithoutProjects(t *testing.T) {
	t.Parallel()
	cfg := workflows.Catalog{Workflows: map[string]workflows.Workflow{"implement": {}}}
	err := refusedTarget(cfg, storage.Request{Workflow: "implement", Project: "shop"})
	if got, want := err.Error(), "connect a project before submitting a task"; got != want {
		t.Fatalf("refusedTarget = %q, want %q", got, want)
	}
}
