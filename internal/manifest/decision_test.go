package manifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const decisionManifest = `
apiVersion: goworker/v1
projects:
  repo: {root: /work/repo, check: {argv: [make, test]}}
profiles:
  reader: {adapter: fake}
  dev: {adapter: fake, access: edit}
workflows:
  demo:
    projects: [repo]
    inputs:
      note: {type: string, max_bytes: 100}
      urgent: {type: boolean}
      place: {type: string, max_bytes: 10, enum: [Lima, Quito, lima]}
    steps:
      - id: classify
        type: agent
        profile: reader
        output:
          fields:
            - {name: kind, type: string, required: true, max_bytes: 20, enum: [invoice, claim, other]}
            - {name: amount, type: decimal}
      - id: route
        type: decision
        unknown: wait
        paths:
          - name: big
            label: Big invoice
            match: all
            rules:
              - {field: classify.kind, is: equals, value: Invoice}
              - {field: classify.amount, is: greater_than, value: "1000"}
            steps:
              - {id: draft, type: agent, profile: dev, check: true}
          - name: other
            rules: [{field: classify.kind, is: equals, value: other}]
            then: finish
        else:
          steps:
            - {id: answer, type: agent, profile: dev, check: true}
          then: continue
      - {id: ok, type: approval, of: [classify]}
`

// loadDecision parses the test manifest with each old text replaced by the next
// one.
func loadDecision(t *testing.T, edits ...string) (configDTO, error) {
	t.Helper()
	text := decisionManifest
	for i := 0; i < len(edits); i += 2 {
		if !strings.Contains(text, edits[i]) {
			t.Fatalf("the manifest has no %q", edits[i])
		}
		text = strings.Replace(text, edits[i], edits[i+1], 1)
	}
	c, err := decode([]byte(text), formatYAML)
	if err != nil {
		t.Fatal(err)
	}
	c = c.normalized()
	return c, c.Validate(decisionAdapters)
}

var decisionAdapters = Adapters{{Name: adapterFake}, {Name: "claude"}}

func decisionFlow(t *testing.T, edits ...string) workflows.Workflow {
	t.Helper()
	c, err := loadDecision(t, edits...)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := c.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	return catalog.Workflows["demo"]
}

func TestImplicitCheckInheritsPath(t *testing.T) {
	flow := decisionFlow(t)
	big, last := workflows.Branch{Decision: "route", Path: "big"}, workflows.Branch{Decision: "route", Path: workflows.ElsePath}
	want := []struct {
		id string
		in workflows.Branch
	}{{"classify", workflows.Branch{}}, {"route", workflows.Branch{}}, {"draft", big}, {"draft.check", big}, {"answer", last}, {"answer.check", last}, {"ok", workflows.Branch{}}}
	if len(flow.Steps) != len(want) {
		t.Fatalf("steps = %+v", flow.Steps)
	}
	for i, step := range flow.Steps {
		if step.ID != want[i].id || step.In != want[i].in {
			t.Errorf("step %d = %s in %+v, want %+v", i, step.ID, step.In, want[i])
		}
	}
	decision := flow.Steps[1].Decision
	if decision == nil || decision.Unknown != "" || len(decision.Paths) != 3 || decision.Paths[0].Label != "Big invoice" || decision.Paths[0].Finish ||
		len(decision.Paths[0].Rules.Rules) != 2 || !decision.Paths[1].Finish || decision.Paths[2].Name != workflows.ElsePath || decision.Paths[2].Finish {
		t.Errorf("decision = %+v", decision)
	}
	if !flow.Steps[0].Unsure || flow.Steps[2].Unsure {
		t.Error("only the step that the decision reads should be asked not to guess")
	}
}

func TestDecisionCanonicalForm(t *testing.T) {
	c, err := loadDecision(t)
	if err != nil {
		t.Fatal(err)
	}
	data, err := c.Canonical(decisionAdapters)
	if err != nil {
		t.Fatal(err)
	}
	again, err := parse(data, decisionAdapters, true)
	if err != nil || !reflect.DeepEqual(again, c) {
		t.Fatalf("parsed again =\n%+v, %v\nwant\n%+v", again, err, c)
	}
	// The default words mean the same as leaving them out.
	bare, err := loadDecision(t, "        unknown: wait\n", "", "            match: all\n", "", "          then: continue\n", "")
	if err != nil {
		t.Fatal(err)
	}
	if other, err := bare.Canonical(decisionAdapters); err != nil || !bytes.Equal(other, data) {
		t.Errorf("canonical forms differ, %v:\n%s\n%s", err, data, other)
	}
	// Normalizing copies: a change of the copy leaves the original alone.
	copied := c.normalized()
	copied.Workflows["demo"].Steps[1].Paths[0].Rules[0].Value = "claim"
	copied.Workflows["demo"].Steps[1].Paths[0].Steps[0].Profile = "reader"
	*copied.Workflows["demo"].Steps[1].Else.Steps[0].Check = false
	if unchanged, err := c.Canonical(decisionAdapters); err != nil || !bytes.Equal(unchanged, data) {
		t.Errorf("a normalized copy shares its paths with the original, %v", err)
	}
}

func TestValidateDecision(t *testing.T) {
	const (
		big    = "workflows.demo.steps[1].paths[0]"
		second = "workflows.demo.steps[1].paths[1]"
		draft  = "{id: draft, type: agent, profile: dev, check: true}"
		amount = `{field: classify.amount, is: greater_than, value: "1000"}`
		finish = "            then: finish\n"
		gate   = "      - {id: ok, type: approval, of: [classify]}\n"
	)
	rule := func(text string) []string { return []string{amount, text} }
	paths := func(count int) []string {
		var added strings.Builder
		for i := range count - 2 {
			fmt.Fprintf(&added, "          - {name: more%d, rules: [{field: files, is: contains, value: x}]}\n", i)
		}
		return []string{"        else:\n", added.String() + "        else:\n"}
	}
	agents := func(count int) string {
		var added strings.Builder
		for i := range count {
			fmt.Fprintf(&added, "              - {id: more%d, type: agent, profile: reader}\n", i)
		}
		return added.String()
	}
	inBig := func(steps string) []string { return []string{"              - " + draft + "\n", steps} }
	for _, tt := range []struct {
		name, code, path string
		edits            []string
	}{
		{name: "valid"},
		{name: "valid without else", edits: []string{"        else:\n          steps:\n            - {id: answer, type: agent, profile: dev, check: true}\n          then: continue\n", ""}},
		{name: "valid with an empty path", edits: inBig("")},
		{name: "valid unknown path", edits: []string{"unknown: wait", "unknown: big"}},
		{name: "valid unknown else", edits: []string{"unknown: wait", "unknown: else"}},
		{name: "valid text input", edits: rule("{field: input.note, is: not_contains, value: x}")},
		{name: "valid yes or no", edits: rule(`{field: input.urgent, is: equals, value: "true"}`)},
		{name: "valid files", edits: rule("{field: files, is: starts_with, value: docs/}")},

		{name: "valid with the most paths", edits: paths(workflows.MaxPaths)},
		{"too many paths", CodeTooLarge, "workflows.demo.steps[1].paths", paths(workflows.MaxPaths + 1)},
		// The other steps are classify, route, answer, and ok.
		{name: "valid with the most steps", edits: inBig(agents(MaxSteps - 4))},
		{"too many steps inside a path", CodeTooLarge, "workflows.demo.steps", inBig(agents(MaxSteps - 3))},
		{"no paths", CodeRequired, "workflows.demo.steps[1].paths", []string{"        paths:\n", "        paths: []\n        ignored:\n"}},
		{"name twice", CodeInvalidValue, second + ".name", []string{"name: other\n", "name: big\n"}},
		{"reserved else", CodeInvalidValue, second + ".name", []string{"name: other\n", "name: else\n"}},
		{"reserved wait", CodeInvalidValue, second + ".name", []string{"name: other\n", "name: wait\n"}},
		{"no name", CodeRequired, second + ".name", []string{"name: other\n", "name: \"\"\n"}},
		{"bad name", CodeInvalidID, second + ".name", []string{"name: other\n", "name: a b\n"}},
		{"unknown match", CodeInvalidValue, big + ".match", []string{"match: all", "match: most"}},
		{"unknown end", CodeInvalidValue, second + ".then", []string{"then: finish", "then: stop"}},
		{"unknown end of else", CodeInvalidValue, "workflows.demo.steps[1].else.then", []string{"then: continue", "then: stop"}},
		{"unknown path for a missing value", CodeInvalidValue, "workflows.demo.steps[1].unknown", []string{"unknown: wait", "unknown: small"}},
		{"label on two lines", CodeInvalidValue, big + ".label", []string{"label: Big invoice", `label: "a\nb"`}},
		{"no rules", CodeRequired, second + ".rules", []string{"rules: [{field: classify.kind, is: equals, value: other}]", "rules: []"}},
		{"too many rules", CodeTooLarge, second + ".rules", []string{"rules: [{field", "rules: [" + strings.Repeat("{field: files, is: contains, value: x}, ", 10) + "{field"}},

		{"field of nothing", CodeInvalidValue, big + ".rules[1].field", rule("{field: amount, is: equals, value: x}")},
		{"unknown input", CodeInvalidValue, big + ".rules[1].field", rule("{field: input.gone, is: equals, value: x}")},
		{"unknown step", CodeUnknownStep, big + ".rules[1].field", rule("{field: gone.kind, is: equals, value: x}")},
		{"later step", CodeForwardRef, big + ".rules[1].field", rule("{field: draft.kind, is: equals, value: x}")},
		{"step without output", CodeInvalidValue, "workflows.demo.steps[2].paths[0].rules[1].field", append(rule("{field: first.kind, is: equals, value: x}"), "      - id: classify\n", "      - {id: first, type: agent, profile: reader}\n      - id: classify\n")},
		{"unknown answer", CodeInvalidValue, big + ".rules[1].field", rule("{field: classify.total, is: equals, value: x}")},
		{"text rule on a number", CodeInvalidValue, big + ".rules[1]", rule("{field: classify.amount, is: contains, value: \"1\"}")},
		{"number rule on a choice", CodeInvalidValue, big + ".rules[1]", rule("{field: classify.kind, is: greater_than, value: \"1\"}")},
		{"no exact number", CodeInvalidValue, big + ".rules[1]", rule("{field: classify.amount, is: equals, value: \"1,000\"}")},
		{"value outside the choices", CodeInvalidValue, big + ".rules[1].value", rule("{field: classify.kind, is: equals, value: invoices}")},
		{"value that names two choices", CodeInvalidValue, big + ".rules[1].value", rule("{field: input.place, is: equals, value: LIMA}")},
		{name: "valid choice in one case", edits: rule("{field: input.place, is: equals, value: quito}")},

		{"three levels", CodeTooLarge, big + ".steps[0].paths[0].steps[0]", inBig(`              - id: second
                type: decision
                paths:
                  - name: a
                    rules: [{field: files, is: contains, value: x}]
                    steps:
                      - id: third
                        type: decision
                        paths: [{name: b, rules: [{field: files, is: contains, value: y}]}]
`)},
		{"step with the ID of a decision", CodeDuplicateStep, "workflows.demo.steps[2].id", []string{"      - id: classify\n", "      - {id: route, type: agent, profile: reader}\n      - id: classify\n"}},
		{"step ID used on another path", CodeDuplicateStep, "workflows.demo.steps[1].else.steps[0].id", []string{"{id: answer,", "{id: draft,"}},
		{"paths of an agent", CodeInvalidValue, "workflows.demo.steps[0].paths", []string{"        profile: reader\n        output:", "        profile: reader\n        paths: [{name: a}]\n        output:"}},
		{"unknown of an approval", CodeInvalidValue, "workflows.demo.steps[2].unknown", []string{"of: [classify]}", "of: [classify], unknown: big}"}},
		{"prompt of a decision", CodeInvalidValue, "workflows.demo.steps[1].prompt", []string{"        unknown: wait\n", "        prompt: Decide.\n"}},

		{"source on another path", CodeInvalidValue, "workflows.demo.steps[2].paths[0].rules[0].field", append(inBig("              - {id: ask, type: agent, profile: reader, output: {fields: [{name: ready, type: boolean}]}}\n"), gate,
			"      - {id: again, type: decision, paths: [{name: a, rules: [{field: ask.ready, is: equals, value: \"true\"}]}]}\n"+gate)},
		{"evidence of a decision", CodeInvalidValue, "workflows.demo.steps[2].of[1]", []string{"of: [classify]", "of: [classify, route]"}},
		{"evidence that may not exist", CodeInvalidValue, "workflows.demo.steps[2].of", []string{"of: [classify]", "of: [draft, answer]"}},
		{"handoff from another path", CodeInvalidValue, "workflows.demo.steps[1].else.steps[0].from[0]", []string{"{id: answer, type: agent, profile: dev,", "{id: answer, type: agent, profile: dev, from: [draft],"}},
		{"handoff from a decision", CodeInvalidValue, "workflows.demo.steps[1].else.steps[0].from[0]", []string{"{id: answer, type: agent, profile: dev,", "{id: answer, type: agent, profile: dev, from: [route],"}},
		{"revise a step of one path", CodeInvalidValue, "workflows.demo.steps[2].revise", []string{"of: [classify]", "of: [classify], revise: draft"}},
		{"judge on another path", CodeInvalidValue, "workflows.demo.steps[1].else.steps[1].judge", append(inBig("              - {id: judge, type: agent, profile: reader, output: {fields: [{name: verdict, type: string, max_bytes: 9}]}}\n"),
			"            - {id: answer, type: agent, profile: dev, check: true}\n", "            - {id: answer, type: agent, profile: dev}\n            - {id: seen, type: approval, of: [answer], judge: judge}\n")},
		{"nobody gets there", CodeInvalidValue, "workflows.demo.steps[2]", append(inBig(""), "match: all", "then: finish", "            - {id: answer, type: agent, profile: dev, check: true}\n", "            - {id: answer, type: agent, profile: reader}\n", "then: continue", "then: finish")},
		{"repairs across paths", CodeInvalidValue, big + ".steps[0].max_fix_attempts", append(inBig("              - {id: draft, type: agent, profile: dev, max_fix_attempts: 1}\n"),
			"            - {id: answer, type: agent, profile: dev, check: true}\n", "            - {id: verify, type: check}\n")},
		{"check on some paths", CodeInvalidValue, "workflows.demo.steps[0]", []string{"      - id: classify\n", "      - {id: write, type: agent, profile: dev}\n      - id: classify\n", finish, ""}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if tt.name == "no paths" {
				c, _ := loadDecision(t)
				c.Workflows["demo"].Steps[1].Paths = nil
				checkDecisionError(t, c.Validate(decisionAdapters), tt.code, tt.path)
				return
			}
			_, err := loadDecision(t, tt.edits...)
			checkDecisionError(t, err, tt.code, tt.path)
		})
	}
}

// checkDecisionError fails unless one of the errors in err has the code at the
// path, or err is nil for no code.
func checkDecisionError(t *testing.T, err error, code, path string) {
	t.Helper()
	if code == "" {
		if err != nil {
			t.Errorf("validate = %v", err)
		}
		return
	}
	var errs Errors
	if !errors.As(err, &errs) || !slices.ContainsFunc(errs, func(e *Error) bool { return e.Code == code && e.Path == path }) {
		t.Errorf("validate = %v, want %s at %s", err, code, path)
	}
}

func TestEditorWithoutCoverRefused(t *testing.T) {
	const gate = "      - {id: ok, type: approval, of: [classify]}\n"
	answer := "            - {id: answer, type: agent, profile: dev, check: true}\n"
	for _, tt := range []struct {
		name, path string
		edits      []string
	}{
		{"a path that edits finishes", "workflows.demo.steps[1].paths[0].steps[0]", []string{"match: all", "then: finish"}},
		{"else that edits finishes", "workflows.demo.steps[1].else.steps[0]", []string{"then: continue", "then: finish"}},
		{"an edit before a path that finishes", "workflows.demo.steps[0]", []string{"      - id: classify\n", "      - {id: write, type: agent, profile: dev, check: true}\n      - id: classify\n"}},
		{"the approval is only on the other path", "workflows.demo.steps[1].paths[0].steps[0]", []string{gate, "", answer, answer + "            - {id: seen, type: approval, of: [answer]}\n"}},
		{"nobody reviews", "workflows.demo.steps[1].else.steps[0]", []string{gate, ""}},
	} {
		for _, policy := range []string{workflows.ApprovalAlways, workflows.ApprovalNever} {
			edits := append(slices.Clone(tt.edits), "apiVersion: goworker/v1\n", "apiVersion: goworker/v1\nrails: {approval: {policy: "+policy+"}}\n")
			_, err := loadDecision(t, edits...)
			t.Run(tt.name+"/"+policy, func(t *testing.T) { checkDecisionError(t, err, CodeReviewMissing, tt.path) })
		}
	}
	// A path that finishes after its own approval takes no review away.
	if _, err := loadDecision(t, "              - {id: draft, type: agent, profile: dev, check: true}\n",
		"              - {id: draft, type: agent, profile: dev, check: true}\n              - {id: seen, type: approval, of: [draft]}\n", "match: all", "then: finish"); err != nil {
		t.Errorf("a path with its own approval = %v", err)
	}
}

func TestConditionalLoosePolicyRefused(t *testing.T) {
	answer := "            - {id: answer, type: agent, profile: dev, check: true}\n"
	for _, tt := range []struct {
		flow, step string
		refused    bool
	}{
		{"always", "never", true}, {"always", "by_risk", true}, {"by_risk", "never", true},
		{"by_risk", "always", false}, {"by_risk", "by_risk", false}, {"never", "never", false},
	} {
		_, err := loadDecision(t, answer, answer+"            - {id: seen, type: approval, of: [answer], policy: "+tt.step+"}\n",
			"    projects: [repo]\n", "    projects: [repo]\n    rails: {approval: {policy: "+tt.flow+"}}\n")
		code := ""
		if tt.refused {
			code = CodeRailCeiling
		}
		t.Run(tt.flow+" "+tt.step, func(t *testing.T) {
			checkDecisionError(t, err, code, "workflows.demo.steps[1].else.steps[1].policy")
		})
	}
	// Below the decision the step may still choose its own, as before.
	if _, err := loadDecision(t, "of: [classify]", "of: [classify], policy: never"); err != nil {
		t.Errorf("policy outside the paths = %v", err)
	}
}

func TestUnreachableReworkTargetRefused(t *testing.T) {
	const gate = "      - {id: ok, type: approval, of: [classify]}\n"
	review := func(step string) string {
		return "{id: review, type: agent, profile: reader, output: {fields: [{name: verdict, type: string, required: true, max_bytes: 9, enum: [approve, changes]}]}, rework: {step: " + step + ", when: {field: verdict, equals: changes}}}\n"
	}
	_, err := loadDecision(t, gate, "      - "+review("draft")+gate)
	checkDecisionError(t, err, CodeInvalidValue, "workflows.demo.steps[2].rework.step")
	draft := "              - {id: draft, type: agent, profile: dev, check: true}\n"
	if _, err := loadDecision(t, draft, draft+"              - "+review("draft")); err != nil {
		t.Errorf("rework inside the path = %v", err)
	}
}

func TestCrossProviderCoversEveryPath(t *testing.T) {
	const team = `team:
  ana: {profile: other, role: reviewer, description: Reviews.}
  pilot: {profile: pilot, role: coordinator, description: Launches work.}
tools: [{name: task.submit, kind: hub, workflows: [launch]}]
`
	const gate = "      - {id: ok, type: approval, of: [classify]}\n"
	edits := []string{
		"workflows:\n", team + "workflows:\n  launch: {projects: [repo], steps: [{id: a, type: agent, profile: reader}, {id: b, type: approval, of: [a]}]}\n",
		"  dev: {adapter: fake, access: edit}\n", "  dev: {adapter: fake, access: edit}\n  far: {adapter: claude, access: edit}\n  other: {adapter: claude}\n  pilot: {adapter: fake, tools: [task.submit]}\n",
		gate, "      - {id: review, type: agent, role: reviewer, cross_provider: true}\n" + gate,
	}
	if _, err := loadDecision(t, edits...); err != nil {
		t.Fatalf("both paths edit on the other provider: %v", err)
	}
	// Not only the last editor counts, since the task can come from any path.
	_, err := loadDecision(t, append(edits, "{id: draft, type: agent, profile: dev,", "{id: draft, type: agent, profile: far,")...)
	checkDecisionError(t, err, CodeInvalidValue, "workflows.demo.steps[2].cross_provider")
	// An editor that always runs before the paths ends the search.
	_, err = loadDecision(t, append(edits, "      - id: classify\n", "      - {id: write, type: agent, profile: far, check: true}\n      - id: classify\n", "            then: finish\n", "")...)
	checkDecisionError(t, err, CodeInvalidValue, "workflows.demo.steps[3].cross_provider")
	// The reviewer inside a path answers for its last editor alone: not for the
	// one before the decision, nor for those of the other paths.
	answer := "            - {id: answer, type: agent, profile: dev, check: true}\n"
	if _, err := loadDecision(t, append(edits[:4:4], "      - id: classify\n", "      - {id: write, type: agent, profile: far, check: true}\n      - id: classify\n", "            then: finish\n", "",
		"{id: draft, type: agent, profile: dev,", "{id: draft, type: agent, profile: far,",
		answer, answer+"            - {id: review, type: agent, role: reviewer, cross_provider: true}\n")...); err != nil {
		t.Errorf("review inside a path = %v", err)
	}
	if _, err := loadDecision(t, append(edits[:4:4], "      - id: classify\n", "      - {id: write, type: agent, profile: dev, check: true}\n      - id: classify\n", "            then: finish\n", "",
		"{id: draft, type: agent, profile: dev,", "{id: draft, type: agent, profile: far,",
		answer, "            - {id: review, type: agent, role: reviewer, cross_provider: true}\n"+answer)...); err != nil {
		t.Errorf("review of the work before the decision = %v", err)
	}
}

func TestOfferedFlowEndsReviewedOnEveryPath(t *testing.T) {
	c, err := loadDecision(t)
	if err != nil {
		t.Fatal(err)
	}
	flow := c.Workflows["demo"]
	if flow.endsReviewed() {
		t.Error("a path that finishes without an approval ends reviewed")
	}
	flow.Steps[1].Paths[1].Then = ""
	if !flow.endsReviewed() {
		t.Error("a flow whose paths all get to the approval does not end reviewed")
	}
	flow.Steps = append(flow.Steps, Step{ID: "last", Type: StepAgent, Profile: "reader"})
	if flow.endsReviewed() {
		t.Error("a step after the approval ends reviewed")
	}
	flow.Steps = []Step{{ID: "route", Type: StepDecision, Paths: []StepPath{{Name: "none", Then: thenFinish}}}, flow.Steps[2]}
	if flow.endsReviewed() {
		t.Error("a path that ends the task without a step ends reviewed")
	}
}

func TestDecisionManifestJSON(t *testing.T) {
	c, err := loadDecision(t)
	if err != nil {
		t.Fatal(err)
	}
	data, err := c.Canonical(decisionAdapters)
	if err != nil {
		t.Fatal(err)
	}
	var tree struct {
		Workflows map[string]struct{ Steps []map[string]json.RawMessage }
	}
	if err := json.Unmarshal(data, &tree); err != nil {
		t.Fatal(err)
	}
	want := `[{"name":"big","label":"Big invoice","rules":[{"field":"classify.kind","is":"equals","value":"Invoice"},{"field":"classify.amount","is":"greater_than","value":"1000"}],` +
		`"steps":[{"id":"draft","type":"agent","profile":"dev","check":true}]},{"name":"other","rules":[{"field":"classify.kind","is":"equals","value":"other"}],"then":"finish"}]`
	if got := string(tree.Workflows["demo"].Steps[1]["paths"]); got != want {
		t.Errorf("paths = %s\nwant    %s", got, want)
	}
}

func TestParseDecisionAlone(t *testing.T) {
	const valid = `{"id":"route","type":"decision","unknown":"big","paths":[{"name":"big","label":"Big","rules":[{"field":"gone.amount","is":"greater_than","value":"1"}],"steps":[{"id":"x","type":"agent"}]}]}`
	decision, err := ParseDecision([]byte(valid))
	if err != nil || decision.Unknown != "big" || len(decision.Paths) != 2 || decision.Paths[0].Label != "Big" || decision.Paths[1].Name != workflows.ElsePath {
		t.Fatalf("decision = %+v, %v", decision, err)
	}
	for _, tt := range []struct{ name, old, new, code, path string }{
		{"no JSON", `{"id"`, `{{`, CodeSyntax, ""},
		{"unknown field", `"unknown"`, `"unknowns"`, CodeUnknownField, "unknowns"},
		{"another type", `"type":"decision"`, `"type":"agent"`, CodeInvalidValue, "type"},
		{"reserved name", `"name":"big"`, `"name":"wait"`, CodeInvalidValue, "paths[0].name"},
		{"comparison of nothing", "greater_than", "more_than", CodeInvalidValue, "paths[0].rules[0]"},
		{"number with a comma", `"value":"1"`, `"value":"1,000"`, CodeInvalidValue, "paths[0].rules[0]"},
	} {
		_, err := ParseDecision([]byte(strings.Replace(valid, tt.old, tt.new, 1)))
		t.Run(tt.name, func(t *testing.T) { checkDecisionError(t, err, tt.code, tt.path) })
	}
	for _, tt := range []struct{ name, data string }{{"nothing", ""}, {"null", "null"}, {"a list", "[]"}} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := ParseDecision([]byte(tt.data)); err == nil {
				t.Errorf("%q is a decision", tt.data)
			}
		})
	}
}
