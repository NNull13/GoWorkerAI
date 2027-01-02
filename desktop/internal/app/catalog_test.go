package app

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/NNull13/GoWorkerAI/desktop/internal/daemon"
	"github.com/NNull13/GoWorkerAI/v2/client"
)

func TestActiveCatalogMapsWorkflowForm(t *testing.T) {
	dir := stubDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/config" {
			t.Errorf("unexpected route %s", r.URL.Path)
		}
		reply(w, 200, client.Revision{Data: []byte(`{
   "projects":{"repo":{"root":"/tmp/a repo"}},
   "profiles":{"unused":{"instructions":"keep outside the form"},"dev":{"timeout":"45m"}},
   "workflows":{"fix":{"projects":["repo"],"inputs":{
    "issue":{"type":"string","required":true,"max_bytes":100},
    "priority":{"type":"integer","enum":["1","2"]},
    "dry_run":{"type":"boolean"},
    "mode":{"type":"string","max_bytes":4,"enum":["safe","fast"]}
   },"steps":[{"id":"implement","type":"agent","profile":"dev","check":true},{"id":"verify","type":"check"},{"id":"plan","type":"agent","role":"coordinator"}]}}
  }`)})
	}))
	b := NewClientBackend(client.New(client.SocketPath(dir)), daemon.Outage{})
	cfg, err := b.config(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	form := cfg.Workflows["fix"]
	if len(form.Projects) != 1 || form.Projects[0] != "repo" || len(form.Inputs) != 4 ||
		form.Inputs["issue"].MaxBytes != 100 || !form.Inputs["issue"].Required ||
		form.Inputs["priority"].Type != "integer" || len(form.Inputs["priority"].Enum) != 2 ||
		form.Inputs["dry_run"].Type != "boolean" || form.Inputs["mode"].Enum[0] != "safe" ||
		len(form.Steps) != 3 || form.Steps[0].Kind != "agent" || !form.Steps[0].Check ||
		form.Steps[1].Kind != "check" || form.Steps[1].Check {
		t.Fatalf("form = %+v", form)
	}
	if form.Steps[0].Profile != "dev" || form.Steps[0].Timeout != "45m" || form.Steps[1].Profile != "" || form.Steps[1].Timeout != "" {
		t.Fatalf("step profile and budget = %+v", form.Steps)
	}
	if form.Steps[2].Role != "coordinator" || form.Steps[2].Profile != "" {
		t.Fatalf("role step = %+v", form.Steps[2])
	}
	// The browser only receives the workflow form, not unrelated configuration.
	raw, err := json.Marshal(cfg.Workflows)
	if err != nil || !json.Valid(raw) || cfg.Projects["repo"].Root != "/tmp/a repo" {
		t.Fatalf("catalog = %+v, form JSON = %s, error = %v", cfg, raw, err)
	}
}

// The step counter of the daemon counts the steps inside the paths, so the window
// needs them in one list that says where each one is.
func TestWorkflowFormListsTheStepsOfDecisions(t *testing.T) {
	t.Parallel()
	const config = `{"steps":[{"id":"classify","type":"agent"},
		{"id":"route","type":"decision","paths":[
			{"name":"big","label":"Big invoice","steps":[{"id":"draft","type":"agent","check":true},
				{"id":"again","type":"decision","paths":[{"name":"a","steps":[{"id":"deep","type":"agent"}]}]}]},
			{"name":"zero","then":"finish"}],
			"else":{"label":"The rest","steps":[{"id":"answer","type":"agent"}]}},
		{"id":"ok","type":"approval"}]}`
	var form workflowForm
	if err := json.Unmarshal([]byte(config), &form); err != nil {
		t.Fatal(err)
	}
	inBig := formBranch{Decision: "route", Path: "big"}
	want := formSteps{
		{ID: "classify", Kind: "agent"},
		{ID: "route", Kind: "decision", Paths: []formPath{{Name: "big", Label: "Big invoice"}, {Name: "zero", Finish: true}, {Name: "else", Label: "The rest"}}},
		{ID: "draft", Kind: "agent", Check: true, In: []formBranch{inBig}},
		{ID: "again", Kind: "decision", In: []formBranch{inBig}, Paths: []formPath{{Name: "a"}, {Name: "else"}}},
		{ID: "deep", Kind: "agent", In: []formBranch{inBig, {Decision: "again", Path: "a"}}},
		{ID: "answer", Kind: "agent", In: []formBranch{{Decision: "route", Path: "else"}}},
		{ID: "ok", Kind: "approval"},
	}
	if !reflect.DeepEqual(form.Steps, want) {
		t.Errorf("steps =\n%+v\nwant\n%+v", form.Steps, want)
	}
	if err := json.Unmarshal([]byte(`{"steps":{}}`), &form); err == nil {
		t.Error("steps that are no list are read")
	}
}

func TestWorkflowFormSaysWhenAnActionAsks(t *testing.T) {
	t.Parallel()
	var form workflowForm
	if err := json.Unmarshal([]byte(`{"steps":[{"id":"pr","type":"action","action":"open_pull_request"},{"id":"tell","type":"action","action":"tell_team","approval":"never"}]}`), &form); err != nil {
		t.Fatal(err)
	}
	want := formSteps{
		{ID: "pr", Kind: "action", Action: "open_pull_request"},
		{ID: "tell", Kind: "action", Action: "tell_team", Approval: "never"},
	}
	if !reflect.DeepEqual(form.Steps, want) {
		t.Errorf("steps = %+v, want %+v", form.Steps, want)
	}
}

func TestCheckoutCommandQuotesShellArguments(t *testing.T) {
	if got := checkoutCommand("/tmp/team's project", "goworker/a"); got != `git -C '/tmp/team'\''s project' switch goworker/a` {
		t.Errorf("checkout = %q", got)
	}
	if got := checkoutCommand("", "goworker/a"); got != "git switch goworker/a" {
		t.Errorf("checkout without root = %q", got)
	}
}

func TestConfigTreatsNotFoundAsUnconfiguredAndCachesRevision(t *testing.T) {
	var calls int
	configured := false
	dir := stubDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if !configured {
			reply(w, http.StatusNotFound, client.ErrorResponse{Code: "NOT_FOUND", Message: "not found"})
			return
		}
		reply(w, http.StatusOK, client.Revision{
			ID:   "rev-1",
			Data: []byte(`{"projects":{"repo":{"root":"/tmp/repo"}},"workflows":{"fix":{"projects":["repo"]}}}`),
		})
	}))
	b := NewClientBackend(client.New(client.SocketPath(dir)), daemon.Outage{})
	cfg, err := b.config(t.Context())
	if err != nil || len(cfg.Workflows) != 0 {
		t.Fatalf("unconfigured daemon config = %+v, %v", cfg, err)
	}
	configured = true
	first, err := b.configForRevision(t.Context(), "rev-1")
	if err != nil || len(first.Workflows) != 1 {
		t.Fatalf("first configured read = %+v, %v", first, err)
	}
	second, err := b.configForRevision(t.Context(), "rev-1")
	if err != nil || len(second.Workflows) != 1 {
		t.Fatalf("cached configured read = %+v, %v", second, err)
	}
	if calls != 2 {
		t.Fatalf("GET /config calls = %d, want 2 (1 before apply + 1 cached)", calls)
	}
}

func TestWorkflowFormDecodesSend(t *testing.T) {
	t.Parallel()
	var form workflowForm
	if err := json.Unmarshal([]byte(`{"steps":[{"id":"send","type":"workflow","workflow":"implement","project":"api","for_each":"split.tasks","wait":false}]}`), &form); err != nil {
		t.Fatal(err)
	}
	step := form.Steps[0]
	if step.Kind != "workflow" || step.Workflow != "implement" || step.Project != "api" || step.ForEach != "split.tasks" || step.Wait == nil || *step.Wait {
		t.Fatalf("send form = %+v", step)
	}
}

// What the daemon says of a configuration names the first place that is wrong.
func TestValidationPath(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ code, message, want string }{
		{"INPUT_INVALID", "INPUT_INVALID at inputs.issue: required input is missing", "inputs.issue"},
		{"CONFIG_INVALID", `INVALID_VALUE at workflows.split.steps[1].with.task: value of "a: b" is wrong`, "workflows.split.steps[1].with.task"},
		{"CONFIG_INVALID", "2 configuration errors:\n\tREQUIRED at workflows.a.projects: name one\n\tREQUIRED at team.b: name it", "workflows.a.projects"},
		{"CONFIG_INVALID", "a decision needs at least one path", ""},
		{"CONFLICT", "REQUIRED at team.b: name it", ""},
	} {
		if got := validationPath(&client.APIError{Code: tt.code, Message: tt.message}); got != tt.want {
			t.Errorf("validationPath(%s, %q) = %q, want %q", tt.code, tt.message, got, tt.want)
		}
	}
}

func TestWorkflowFormKeepsTheBranches(t *testing.T) {
	t.Parallel()
	var cfg activeCatalog
	if err := json.Unmarshal([]byte(`{"profiles":{"dev":{"timeout":"45m"}},"workflows":{"fix":{"steps":[
  {"id":"route","type":"decision","paths":[{"name":"big","steps":[
   {"id":"both","type":"parallel","on_failure":"continue","branches":[
    {"name":"code","label":"The code","steps":[{"id":"ask","type":"decision","paths":[{"name":"yes","steps":[{"id":"code","type":"agent","profile":"dev"}]}]}]},
    {"name":"docs","steps":[{"id":"docs","type":"agent","profile":"dev"}]}]}]}]},
  {"id":"gate","type":"approval"}]}}}`), &cfg); err != nil {
		t.Fatal(err)
	}
	resolveStepBudgets(&cfg)
	steps := cfg.Workflows["fix"].Steps
	if len(steps) != 3 || steps[1].ID != "both" || steps[1].OnFailure != "continue" || len(steps[1].In) != 1 || steps[2].ID != "gate" {
		t.Fatalf("steps = %+v", steps)
	}
	want := []formParallel{
		{Name: "code", Label: "The code", Steps: formSteps{
			{ID: "ask", Kind: "decision", Paths: []formPath{{Name: "yes"}, {Name: "else"}}},
			{ID: "code", Kind: "agent", Profile: "dev", Timeout: "45m", In: []formBranch{{Decision: "ask", Path: "yes"}}},
		}},
		{Name: "docs", Steps: formSteps{{ID: "docs", Kind: "agent", Profile: "dev", Timeout: "45m"}}},
	}
	if !reflect.DeepEqual(steps[1].Branches, want) {
		t.Fatalf("branches = %+v, want %+v", steps[1].Branches, want)
	}
}
