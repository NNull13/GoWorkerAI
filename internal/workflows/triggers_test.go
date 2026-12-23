package workflows

import (
	"slices"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
)

func TestTriggerAuthorityChanges(t *testing.T) {
	prior := Trigger{Source: "schedule", Project: "repo", Workflow: "review",
		Cron: "0 9 * * *", Timezone: "UTC", CatchUp: "once",
		Inputs: map[string]string{"brief": "{{.slot}}"}, Limits: TriggerLimits{MaxOpen: 3},
		Conditions: triggers.Conditions{Rules: []triggers.Rule{{Field: "title", Is: "contains", Value: "release"}}}}
	with := func(trigger Trigger) Catalog {
		return Catalog{Triggers: map[string]Trigger{"review": trigger}}
	}
	for _, tt := range []struct {
		name   string
		change func(*Trigger)
		widens bool
	}{
		{"same", func(*Trigger) {}, false},
		{"target", func(t *Trigger) { t.Workflow = "deliver" }, true},
		{"mapping", func(t *Trigger) { t.Inputs = map[string]string{"brief": "new brief"} }, true},
		{"time", func(t *Trigger) { t.Cron = "0 8 * * *" }, true},
		{"branch", func(t *Trigger) { t.Branch = "develop" }, true},
		{"all", func(t *Trigger) { t.CatchUp = "all" }, true},
		{"skip", func(t *Trigger) { t.CatchUp = "skip" }, false},
		{"unlimited", func(t *Trigger) { t.Limits.MaxOpen = 0 }, true},
		{"raise limit", func(t *Trigger) { t.Limits.MaxOpen++ }, true},
		{"lower limit", func(t *Trigger) { t.Limits.MaxOpen-- }, false},
		{"same conditions", func(t *Trigger) { t.Conditions.Rules = slices.Clone(t.Conditions.Rules) }, false},
		{"other conditions", func(t *Trigger) { t.Conditions.Match = triggers.MatchAny }, true},
		{"no conditions", func(t *Trigger) { t.Conditions = triggers.Conditions{} }, true},
		{"set limit", func(t *Trigger) { t.Limits.MaxPerHour = 2 }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			next := prior
			tt.change(&next)
			got := AuthorityChanges(with(prior), with(next))
			var want []string
			if tt.widens {
				want = []string{"trigger/review"}
			}
			if !slices.Equal(got, want) {
				t.Fatalf("changes = %v, want %v", got, want)
			}
		})
	}
}
