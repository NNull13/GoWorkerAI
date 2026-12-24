package workflows

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/rules"
)

// block is a list of steps as a manifest nests them. The tests write flows as
// trees and compare the flat workflow with what the tree says.
type block []node

type node struct {
	id    string
	kind  StepKind
	paths []way // of a decision; the last one is ElsePath
}

type way struct {
	name   string
	finish bool
	steps  block
}

func (b block) flatten(in Branch) []Step {
	var steps []Step
	for _, n := range b {
		step := Step{ID: n.id, Kind: n.kind, In: in}
		if n.kind != StepDecision {
			steps = append(steps, step)
			continue
		}
		step.Decision = &Decision{}
		var inside []Step
		for _, p := range n.paths {
			step.Decision.Paths = append(step.Decision.Paths, Path{Name: p.name, Finish: p.finish})
			inside = append(inside, p.steps.flatten(Branch{n.id, p.name})...)
		}
		steps = append(append(steps, step), inside...)
	}
	return steps
}

// route is one way through a tree: the steps it runs and the paths it takes.
type route struct {
	steps    []string
	taken    Taken
	finished bool
}

func (b block) routes() []route {
	ways := []route{{taken: Taken{}}}
	for _, n := range b {
		var next []route
		for _, r := range ways {
			if r.finished {
				next = append(next, r)
				continue
			}
			r.steps = append(slices.Clone(r.steps), n.id)
			if n.kind != StepDecision {
				next = append(next, r)
				continue
			}
			for _, p := range n.paths {
				for _, inside := range p.steps.routes() {
					taken := Taken{n.id: p.name}
					for _, from := range []Taken{r.taken, inside.taken} {
						for decision, path := range from {
							taken[decision] = path
						}
					}
					next = append(next, route{append(slices.Clone(r.steps), inside.steps...), taken, inside.finished || p.finish})
				}
			}
		}
		ways = next
	}
	return ways
}

// randomBlock returns a tree with decisions up to depth levels deep.
func randomBlock(r *rand.Rand, depth int, next *int) block {
	var b block
	for range r.IntN(4) {
		*next++
		n := node{id: fmt.Sprintf("s%d", *next), kind: []StepKind{StepAgent, StepApproval, StepCheck}[r.IntN(3)]}
		if depth > 0 && r.IntN(2) == 0 {
			n.kind = StepDecision
			for i := range r.IntN(3) {
				n.paths = append(n.paths, way{fmt.Sprintf("p%d", i), r.IntN(4) == 0, randomBlock(r, depth-1, next)})
			}
			n.paths = append(n.paths, way{ElsePath, r.IntN(4) == 0, randomBlock(r, depth-1, next)})
		}
		b = append(b, n)
	}
	return b
}

// TestWorkflowRoutesMatchTheTree checks Route, Covers, Reachable, RunsBefore and
// CanPrecede on random trees against every way through each tree.
func TestWorkflowRoutesMatchTheTree(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(7, 11))
	for range 4000 {
		var count int
		tree := randomBlock(r, MaxDecisionDepth, &count)
		w := Workflow{Steps: tree.flatten(Branch{})}
		ways := tree.routes()
		if len(ways) > 400 {
			continue
		}
		approves := func(s Step) bool { return s.Kind == StepApproval }
		after, whole := w.Covers(approves)
		wantAfter, wantWhole := make([]Cover, len(w.Steps)), Cover{Every: true}
		for i := range wantAfter {
			wantAfter[i].Every = true
		}
		runsBefore, canPrecede := map[[2]int]bool{}, map[[2]int]bool{}
		for i := range w.Steps {
			for j := range w.Steps {
				runsBefore[[2]int{i, j}] = i < j
			}
		}
		for _, way := range ways {
			for i, step := range w.Steps {
				at := slices.Index(way.steps, step.ID)
				want := RouteSkips
				if at >= 0 {
					want = RouteRuns
				}
				if got := w.Route(i, way.taken); got != want {
					t.Fatalf("%+v\nroute of %s with %v = %d, want %d", tree, step.ID, way.taken, got, want)
				}
				if at < 0 {
					continue
				}
				covered := slices.ContainsFunc(way.steps[at+1:], func(id string) bool { s, _, _ := w.Step(id); return approves(s) })
				wantAfter[i].Every, wantAfter[i].Some = wantAfter[i].Every && covered, wantAfter[i].Some || covered
				for j, later := range w.Steps {
					if i < j && slices.Contains(way.steps, later.ID) {
						canPrecede[[2]int{i, j}] = true
					}
				}
				for j := range w.Steps[:i] {
					if !slices.Contains(way.steps, w.Steps[j].ID) {
						runsBefore[[2]int{j, i}] = false
					}
				}
			}
			covered := slices.ContainsFunc(way.steps, func(id string) bool { s, _, _ := w.Step(id); return approves(s) })
			wantWhole.Every, wantWhole.Some = wantWhole.Every && covered, wantWhole.Some || covered
		}
		reached := func(i int) bool {
			return slices.ContainsFunc(ways, func(way route) bool { return slices.Contains(way.steps, w.Steps[i].ID) })
		}
		if whole != wantWhole {
			t.Fatalf("%+v\ncover of the workflow = %+v, want %+v", tree, whole, wantWhole)
		}
		for i := range w.Steps {
			if got := w.Reachable(i); got != reached(i) {
				t.Fatalf("%+v\nreachable %s = %t", tree, w.Steps[i].ID, got)
			}
			if !reached(i) {
				continue // Behind a decision whose paths all finish the task.
			}
			if after[i] != wantAfter[i] {
				t.Fatalf("%+v\ncover after %s = %+v, want %+v", tree, w.Steps[i].ID, after[i], wantAfter[i])
			}
			for j := range w.Steps {
				if pair := [2]int{i, j}; reached(j) && (w.RunsBefore(i, j) != runsBefore[pair] || w.CanPrecede(i, j) != canPrecede[pair]) {
					t.Fatalf("%+v\n%s and %s: runs before %t, can precede %t, want %t, %t", tree, w.Steps[i].ID, w.Steps[j].ID,
						w.RunsBefore(i, j), w.CanPrecede(i, j), runsBefore[pair], canPrecede[pair])
				}
			}
		}
	}
}

func TestRouteOfAnOpenDecision(t *testing.T) {
	t.Parallel()
	tree := block{{id: "d", kind: StepDecision, paths: []way{
		{"a", false, block{{id: "inner", kind: StepDecision, paths: []way{{ElsePath, false, block{{id: "deep", kind: StepAgent}}}}}}},
		{ElsePath, true, nil},
	}}, {id: "end", kind: StepApproval}}
	w := Workflow{Steps: tree.flatten(Branch{})}
	for _, tt := range []struct {
		name  string
		taken Taken
		want  []Route // d, inner, deep, end
	}{
		{"nothing taken", nil, []Route{RouteRuns, RouteOpen, RouteOpen, RouteRuns}},
		{"outer taken", Taken{"d": "a"}, []Route{RouteRuns, RouteRuns, RouteOpen, RouteRuns}},
		{"finishes", Taken{"d": ElsePath}, []Route{RouteRuns, RouteSkips, RouteSkips, RouteSkips}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			for i, want := range tt.want {
				if got := w.Route(i, tt.taken); got != want {
					t.Errorf("route of %s = %d, want %d", w.Steps[i].ID, got, want)
				}
			}
		})
	}
}

func agentsAndApprovals(steps ...string) block {
	var b block
	for _, id := range steps {
		kind := StepAgent
		if strings.HasPrefix(id, "ok") {
			kind = StepApproval
		}
		b = append(b, node{id: id, kind: kind})
	}
	return b
}

// uncovered lists the agent steps that some way runs without a later approval.
func uncovered(b block) []string {
	w := Workflow{Steps: b.flatten(Branch{})}
	after, _ := w.Covers(func(s Step) bool { return s.Kind == StepApproval })
	var ids []string
	for i, step := range w.Steps {
		if step.Kind == StepAgent && !after[i].Every {
			ids = append(ids, step.ID)
		}
	}
	return ids
}

func TestFinishingPathNeedsItsReview(t *testing.T) {
	t.Parallel()
	flow := func(finish bool, inside ...string) block {
		return append(agentsAndApprovals("before"), node{id: "d", kind: StepDecision, paths: []way{
			{"a", finish, agentsAndApprovals(inside...)}, {ElsePath, false, nil},
		}}, node{id: "ok", kind: StepApproval})
	}
	for _, tt := range []struct {
		name string
		flow block
		want []string
	}{
		{"continues to the review", flow(false, "edit"), nil},
		{"finishes without one", flow(true, "edit"), []string{"before", "edit"}},
		{"finishes with its own", flow(true, "edit", "ok-inside"), nil},
		{"edits after its own", flow(true, "ok-inside", "edit"), []string{"edit"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := uncovered(tt.flow); !slices.Equal(got, tt.want) {
				t.Errorf("uncovered = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestElseOnlyCover(t *testing.T) {
	t.Parallel()
	// Only Otherwise has a review: the other path would deliver the edit without one.
	flow := append(agentsAndApprovals("edit"), node{id: "d", kind: StepDecision, paths: []way{
		{"small", false, nil}, {ElsePath, false, agentsAndApprovals("ok")},
	}})
	if got := uncovered(flow); !slices.Equal(got, []string{"edit"}) {
		t.Errorf("uncovered = %v, want the edit", got)
	}
}

func TestNestedCover(t *testing.T) {
	t.Parallel()
	flow := func(inner ...string) block {
		return append(agentsAndApprovals("edit"), node{id: "outer", kind: StepDecision, paths: []way{
			{"a", false, block{{id: "inner", kind: StepDecision, paths: []way{
				{"b", false, agentsAndApprovals("ok-b")}, {ElsePath, false, agentsAndApprovals(inner...)},
			}}}},
			{ElsePath, false, agentsAndApprovals("ok-else")},
		}})
	}
	if got := uncovered(flow("ok-inner")); got != nil {
		t.Errorf("every way has a review, but uncovered = %v", got)
	}
	if got := uncovered(flow("late")); !slices.Equal(got, []string{"edit", "late"}) {
		t.Errorf("uncovered = %v, want edit and late", got)
	}
}

func decisionRule(field, is, value string) rules.Rule {
	return rules.Rule{Field: field, Is: is, Value: value}
}

// invoiceDecision takes big for an invoice over 1000, claim for a claim, and
// Otherwise for the rest.
func invoiceDecision(unknown string) Decision {
	return Decision{Unknown: unknown, Paths: []Path{
		{Name: "big", Label: "Big invoice", Rules: rules.Set{Rules: []rules.Rule{
			decisionRule("classify.kind", "equals", "invoice"), decisionRule("classify.amount", "greater_than", "1000")}}},
		{Name: "claim", Rules: rules.Set{Rules: []rules.Rule{decisionRule("classify.kind", "equals", "claim")}}, Finish: true},
		{Name: ElsePath},
	}}
}

func TestDecisionRule(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, handoff, unknown string
		path                   string
		missing                []string
	}{
		{"first path", `{"kind":"invoice","amount":1000.01}`, "", "big", nil},
		{"not more than itself", `{"kind":"invoice","amount":1000}`, "", ElsePath, nil},
		{"second path without the amount", `{"kind":"claim"}`, "", "claim", nil},
		{"otherwise", `{"kind":"other"}`, "", ElsePath, nil},
		// It could be a big one, so it is neither a small one nor something else.
		{"an invoice without an amount waits", `{"kind":"invoice"}`, "", "", []string{"classify.amount"}},
		{"an invoice without an amount takes the chosen path", `{"kind":"invoice"}`, "big", "big", []string{"classify.amount"}},
		{"nothing known", `{}`, "", "", []string{"classify.kind", "classify.amount"}},
		{"null is no value", `{"kind":null,"amount":5}`, "", "", []string{"classify.kind"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := invoiceDecision(tt.unknown)
			ruling := d.Rule(d.Values(nil, map[string]StepEvidence{"classify": {Output: tt.handoff, Handoff: true}}, nil))
			if ruling.Path != tt.path || !slices.Equal(ruling.Missing, tt.missing) {
				t.Errorf("path %q missing %v, want %q missing %v", ruling.Path, ruling.Missing, tt.path, tt.missing)
			}
		})
	}
}

func TestDecisionReadings(t *testing.T) {
	t.Parallel()
	d := invoiceDecision("")
	ruling := d.Rule(d.Values(nil, map[string]StepEvidence{"classify": {Output: `{"kind":"invoice","amount":1850.5}`, Handoff: true}}, nil))
	got, err := json.Marshal(ruling)
	want := `{"path":"big","readings":[{"path":"big","field":"classify.kind","is":"equals","value":"invoice","got":"invoice","met":"yes"},` +
		`{"path":"big","field":"classify.amount","is":"greater_than","value":"1000","got":"1850.5","met":"yes"}]}`
	if err != nil || string(got) != want {
		t.Errorf("ruling = %s, %v\nwant %s", got, err, want)
	}
	long := readingText(strings.Repeat("é", 200))
	if len(*long) > maxReadingBytes+len("…") || !strings.HasSuffix(*long, "é…") {
		t.Errorf("a long value is kept as %q", *long)
	}
}

func TestDecisionValues(t *testing.T) {
	t.Parallel()
	d := Decision{Paths: []Path{{Name: "a", Rules: rules.Set{Rules: []rules.Rule{
		decisionRule("input.a.b", "equals", "x"), decisionRule("input.gone", "equals", "x"), decisionRule("input.empty", "equals", "x"),
		decisionRule("step.one.amount", "equals", "1"), decisionRule("plain.text", "equals", "x"), decisionRule("skipped.kind", "equals", "x"),
		decisionRule(FilesField, "starts_with", "docs/"),
	}}}, {Name: ElsePath}}}
	got := d.Values(json.RawMessage(`{"a.b":"x","empty":"","other":1}`), map[string]StepEvidence{
		"step.one": {Output: `{"amount":12345678901234567890.01,"spare":true}`, Handoff: true},
		// The report of a step without typed fields is text, whatever it looks like.
		"plain": {Output: `{"text":"x"}`},
	}, []string{"docs/API.md"})
	want := map[string]any{"input.a.b": "x", "input.empty": "", "step.one.amount": json.Number("12345678901234567890.01"), "files": []string{"docs/API.md"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("values = %#v\nwant %#v", got, want)
	}
}

func decisionCatalog() Catalog {
	cat := authorityFixture()
	d := invoiceDecision("")
	cat.Workflows["flow"] = Workflow{Projects: []string{"repo"}, Steps: []Step{
		{ID: "classify", Kind: StepAgent, Profile: "agent"},
		{ID: "route", Kind: StepDecision, Decision: &d},
		{ID: "check-invoice", Kind: StepAgent, Profile: "agent", In: Branch{"route", "big"}},
		{ID: "review", Kind: StepApproval, Of: []string{"classify"}},
	}}
	return cat
}

func TestRuleEditChangesAuthority(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		edit func(steps []Step, d *Decision)
		want bool
	}{
		{"nothing", func([]Step, *Decision) {}, false},
		{"label", func(_ []Step, d *Decision) { d.Paths[0].Label = "Large invoice" }, false},
		{"spelled default match", func(_ []Step, d *Decision) { d.Paths[0].Rules.Match = rules.MatchAll }, false},
		{"match", func(_ []Step, d *Decision) { d.Paths[0].Rules.Match = rules.MatchAny }, true},
		{"value", func(_ []Step, d *Decision) { d.Paths[0].Rules.Rules[1].Value = "5000" }, true},
		{"comparison", func(_ []Step, d *Decision) { d.Paths[0].Rules.Rules[1].Is = "less_than" }, true},
		{"finish", func(_ []Step, d *Decision) { d.Paths[1].Finish = false }, true},
		{"path name", func(_ []Step, d *Decision) { d.Paths[1].Name = "complaint" }, true},
		{"path order", func(_ []Step, d *Decision) { d.Paths[0], d.Paths[1] = d.Paths[1], d.Paths[0] }, true},
		{"unknown", func(_ []Step, d *Decision) { d.Unknown = "big" }, true},
		{"step moved out of the path", func(steps []Step, _ *Decision) { steps[2].In = Branch{} }, true},
		{"step moved to another path", func(steps []Step, _ *Decision) { steps[2].In.Path = "claim" }, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			next := decisionCatalog()
			steps := next.Workflows["flow"].Steps
			tt.edit(steps, steps[1].Decision)
			if got := len(AuthorityChanges(decisionCatalog(), next)) > 0; got != tt.want {
				t.Errorf("authority changed = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestContinues(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		taken Taken
		done  int
		edit  func(w *Workflow)
		want  bool
	}{
		{"same", Taken{"route": "big"}, 3, func(*Workflow) {}, true},
		{"a label", Taken{"route": "big"}, 3, func(w *Workflow) { w.Steps[1].Decision.Paths[0].Label = "x" }, true},
		{"a step added after", Taken{"route": "big"}, 3, func(w *Workflow) { w.Steps = append(w.Steps, Step{ID: "new"}) }, true},
		{"a done step renamed", nil, 1, func(w *Workflow) { w.Steps[0].ID = "x" }, false},
		{"a step added before", nil, 1, func(w *Workflow) { w.Steps = append([]Step{{ID: "new"}}, w.Steps...) }, false},
		{"fewer steps than done", nil, 4, func(w *Workflow) { w.Steps = w.Steps[:3] }, false},
		{"a done step moved to another path", Taken{"route": "big"}, 3, func(w *Workflow) { w.Steps[2].In.Path = "claim" }, false},
		{"a decision not taken yet", nil, 1, func(w *Workflow) { w.Steps[1].Decision.Paths[0].Name = "x" }, true},
		// A later round goes back to an earlier step, and keeps the path.
		{"a decision taken in an earlier round", Taken{"route": "big"}, 0, func(w *Workflow) { w.Steps[1].Decision.Paths[0].Rules.Rules = nil }, false},
		{"a decision taken in an earlier round, removed", Taken{"route": "big"}, 0, func(w *Workflow) { w.Steps = w.Steps[:1] }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			next := decisionCatalog().Workflows["flow"]
			tt.edit(&next)
			if got := decisionCatalog().Workflows["flow"].Continues(next, tt.taken, tt.done); got != tt.want {
				t.Errorf("continues = %t, want %t", got, tt.want)
			}
		})
	}
}

// TestTryGivesThePathOfARealRun compares values that a person writes with the
// same ones from the inputs and the handoff of a task.
func TestTryGivesThePathOfARealRun(t *testing.T) {
	t.Parallel()
	decision := Decision{Paths: []Path{
		{Name: "big", Rules: rules.Set{Rules: []rules.Rule{{Field: "a.kind", Is: "equals", Value: "invoice"}, {Field: "input.amount", Is: "greater_than", Value: "1000"}}}},
		{Name: "urgent", Rules: rules.Set{Match: rules.MatchAny, Rules: []rules.Rule{{Field: "a.urgent", Is: "equals", Value: "true"}, {Field: FilesField, Is: "starts_with", Value: "docs/"}}}},
		{Name: ElsePath},
	}}
	texts := func(values ...string) []json.RawMessage {
		out := []json.RawMessage{nil}
		for _, value := range values {
			out = append(out, json.RawMessage(value))
		}
		return out
	}
	paths := map[string]int{}
	for _, kind := range texts(`"invoice"`, `"other"`, `""`) {
		for _, amount := range texts("1000", "1000.01", "null") {
			for _, urgent := range texts("true", "false") {
				for _, files := range texts(`[]`, `["docs/a.md","b.go"]`) {
					fields, inputs, tried := map[string]json.RawMessage{}, map[string]json.RawMessage{}, map[string]json.RawMessage{}
					set := func(target map[string]json.RawMessage, name, field string, value json.RawMessage) {
						if value != nil {
							target[name], tried[field] = value, value
						}
					}
					set(fields, "kind", "a.kind", kind)
					set(fields, "urgent", "a.urgent", urgent)
					set(inputs, "amount", "input.amount", amount)
					var changed []string
					if files != nil {
						tried[FilesField] = files
						if err := json.Unmarshal(files, &changed); err != nil {
							t.Fatal(err)
						}
					}
					handoff, _ := json.Marshal(fields)
					task, _ := json.Marshal(inputs)
					run := decision.Rule(decision.Values(task, map[string]StepEvidence{"a": {Output: string(handoff), Handoff: true}}, changed))
					got, err := decision.Try(tried)
					if err != nil || !reflect.DeepEqual(got, run) {
						t.Fatalf("try %v = %+v, %v, want %+v", tried, got, err, run)
					}
					paths[got.Path]++
				}
			}
		}
	}
	if len(paths) != 4 {
		t.Errorf("paths = %v, want each of them and a wait for a person", paths)
	}
}

func TestTryRefusesValuesThatNoFieldHolds(t *testing.T) {
	t.Parallel()
	decision := Decision{Paths: []Path{{Name: "a", Rules: rules.Set{Rules: []rules.Rule{{Field: "input.x", Is: "equals", Value: "1"}}}}, {Name: ElsePath}}}
	for _, tt := range []struct{ name, field, value string }{
		{"field that no rule reads", "input.y", "1"},
		{"object", "input.x", "{}"},
		{"list of numbers", "input.x", "[1]"},
		{"broken JSON", "input.x", "{"},
		{"nothing", "input.x", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := decision.Try(map[string]json.RawMessage{tt.field: json.RawMessage(tt.value)}); err == nil || !strings.Contains(err.Error(), tt.field) {
				t.Errorf("Try = %v, want an error that names %s", err, tt.field)
			}
		})
	}
}
