package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// editorScript runs the flow editor on the starter team: it builds the editor
// state of a workflow, applies an edit to it and prints the workflow before
// and after, the whole edited configuration and the roles the selector offers.
const editorScript = `
const fs = require("node:fs");
const vm = require("node:vm");
const node = (tag, className, text) => ({
  tag, className, text, children: [],
  append(...kids) { this.children.push(...kids); },
  setAttribute() {},
});
const logic = require(process.argv[1]);
const [logicPath, views, root, workflowName, setup, edit] = process.argv.slice(1);
const config = logic.starterManifest({
  root, name: "app", check: logic.checkArgv("go test ./...", null),
  implementer: "codex", reviewer: "claude", coordinator: "claude",
});
new Function("config", setup)(config);
const refused = [];
const shown = {
  set textContent(message) { refused.push(message); },
  setAttribute() {}, focus() {}, scrollIntoView() {}, classList: { add() {}, remove() {} }, querySelector: () => shown,
};
const fake = Object.assign(Object.create(shown), { querySelectorAll: () => [fake], append() {} });
const view = vm.createContext({
  GoWorkerLogic: logic, currentConfig: config,
  t: (key) => key,
  inputLabelText: (name) => name,
  tn: (key, params) => key + "|" + params.role + "|" + params.count,
  element: node,
  $: () => fake,
});
for (const name of ["decisions", "decision_editor", "workflows"]) vm.runInContext(fs.readFileSync(views + "/" + name + ".js", "utf8"), view);
const state = view.buildInitialEditorState(workflowName, null, null);
view.workflowEditorState = state;
Object.assign(view, { renderEditorSteps() {}, focusFlow() {}, announceFlow() {} });
new Function("state", "view", edit)(state, view);
state.projects = ["app"];
view.refused = refused;
view.published = vm.runInContext("validateWorkflowFormBeforePublish()", view);
const edited = logic.applyWorkflowEdit(config, view.editorStateToEditPayload(state));
process.stdout.write(JSON.stringify({
  before: config.workflows[workflowName],
  after: edited.workflows[workflowName],
  config: edited,
  options: view.roleOptionsList(config, state.steps[0].role),
  published: view.published,
  refused,
  pills: state.steps.map((s) => view.buildMiniStepPill(s, new Map()).children[1].text),
  selects: state.steps.map((s) => view.memberSelectValue(s)),
}));`

type editorResult struct {
	Before  map[string]any   `json:"before"`
	After   map[string]any   `json:"after"`
	Config  json.RawMessage  `json:"config"`
	Options []map[string]any `json:"options"`

	Published bool     `json:"published"`
	Refused   []string `json:"refused"`
	Pills     []string `json:"pills"`
	Selects   []string `json:"selects"`
}

func runEditor(t *testing.T, workflow, setup, edit string) editorResult {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	logic, err := filepath.Abs("frontend/logic.js")
	if err != nil {
		t.Fatal(err)
	}
	views, err := filepath.Abs("frontend/app/views")
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), node, "-e", editorScript, logic, views, t.TempDir(), workflow, setup, edit).Output()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		t.Fatalf("node: %v: %s", err, exitErr.Stderr)
	} else if err != nil {
		t.Fatal(err)
	}
	var got editorResult
	if err = json.Unmarshal(out, &got); err != nil {
		t.Fatalf("decode editor output: %v: %s", err, out)
	}
	return got
}

// step returns the step with the given ID of a decoded workflow.
func step(t *testing.T, workflow map[string]any, id string) map[string]any {
	t.Helper()
	steps, _ := workflow["steps"].([]any)
	for _, raw := range steps {
		if s, ok := raw.(map[string]any); ok && s["id"] == id {
			return s
		}
	}
	t.Fatalf("workflow has no step %q", id)
	return nil
}

func TestFlowEditorSavesRoleSteps(t *testing.T) {
	t.Parallel()
	binary := buildGoworker(t)
	tests := []struct {
		name, workflow, setup, edit string
		want                        func(t *testing.T, wf map[string]any)
		validate                    bool
		wantInvalid                 string
		wantRoles                   []map[string]any
		wantRefused                 string
		wantPills                   []string
		wantSelects                 []string
	}{
		{name: "implement saved without changes", workflow: "implement", validate: true},
		{name: "big-goal saved without changes", workflow: "big-goal", validate: true},
		{
			name: "role to member", workflow: "implement", edit: `state.steps[0].role = ""; state.steps[0].profile = "implementer";`, validate: true,
			want: func(t *testing.T, wf map[string]any) {
				s := step(t, wf, "implement")
				delete(s, "role")
				s["profile"] = "implementer"
			},
		},
		{
			name: "role to member drops cross_provider", workflow: "implement", validate: true,
			setup: `config.workflows.implement.steps[1].cross_provider = true;`,
			edit:  `state.steps[1].role = ""; state.steps[1].profile = "reviewer";`,
			want: func(t *testing.T, wf map[string]any) {
				s := step(t, wf, "review")
				delete(s, "role")
				delete(s, "cross_provider")
				s["profile"] = "reviewer"
			},
		},
		{
			name: "member to role", workflow: "implement", validate: true,
			setup: `Object.assign(config.workflows.implement.steps[0], {profile: "implementer"}); delete config.workflows.implement.steps[0].role;`,
			edit:  `state.steps[0].profile = ""; state.steps[0].role = "Implementer";`,
			want: func(t *testing.T, wf map[string]any) {
				s := step(t, wf, "implement")
				delete(s, "profile")
				s["role"] = "Implementer"
			},
		},
		{
			name: "role nobody has", workflow: "implement", edit: `state.steps[0].role = "Ghost";`,
			wantInvalid: `unknown team role "Ghost"`,
			want: func(t *testing.T, wf map[string]any) {
				step(t, wf, "implement")["role"] = "Ghost"
			},
			wantRefused: "workflows.step.role_nobody",
			wantRoles: []map[string]any{
				{"value": "Coordinator", "label": "workflows.step.role_option|Coordinator|1"},
				{"value": "Implementer", "label": "workflows.step.role_option|Implementer|1"},
				{"value": "Reviewer", "label": "workflows.step.role_option|Reviewer|1"},
				{"value": "Ghost", "label": "Ghost"},
			},
		},
		{
			name: "step with neither role nor profile", workflow: "implement", edit: `state.steps[0].role = ""; state.steps[0].profile = "";`,
			wantRefused: "workflows.step.member_required", wantSelects: []string{"", "role:Reviewer", ""},
			want: func(t *testing.T, wf map[string]any) {
				s := step(t, wf, "implement")
				delete(s, "role")
				s["profile"] = ""
			},
		},
		{
			name: "payload with no role and an empty profile keeps the role", workflow: "implement",
			edit:        `delete state.steps[0].role; state.steps[0].profile = "";`,
			wantRefused: "workflows.step.member_required",
		},
		{
			name: "pill shows the role name", workflow: "implement",
			wantPills: []string{"workflows.step.kind.agent · Implementer", "workflows.step.kind.agent · Reviewer", "workflows.step.kind.approval"}, wantSelects: []string{"role:Implementer", "role:Reviewer", ""},
		},
		{
			name: "pill shows the profile of a member", workflow: "implement", edit: `state.steps[0].role = ""; state.steps[0].profile = "implementer";`,
			want: func(t *testing.T, wf map[string]any) {
				s := step(t, wf, "implement")
				delete(s, "role")
				s["profile"] = "implementer"
			},
			wantPills: []string{"workflows.step.kind.agent · implementer", "workflows.step.kind.agent · Reviewer", "workflows.step.kind.approval"}, wantSelects: []string{"profile:implementer", "role:Reviewer", ""},
		},
		{
			name: "unrelated edit keeps rework, revise, judge and output", workflow: "implement", edit: `state.steps[1].prompt = "Look again.";`,
			want: func(t *testing.T, wf map[string]any) {
				step(t, wf, "review")["prompt"] = "Look again."
			},
		},
		{
			name: "unrelated edit keeps wake", workflow: "big-goal", edit: `state.steps[0].prompt = "Be brief.";`,
			want: func(t *testing.T, wf map[string]any) {
				step(t, wf, "coordinate")["prompt"] = "Be brief."
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := runEditor(t, tt.workflow, tt.setup, tt.edit)
			want := got.Before
			if tt.want != nil {
				tt.want(t, want)
			}
			if !reflect.DeepEqual(got.After, want) {
				t.Errorf("saved workflow\n got: %v\nwant: %v", got.After, want)
			}
			if tt.wantRoles != nil && !reflect.DeepEqual(got.Options, tt.wantRoles) {
				t.Errorf("role options = %v, want %v", got.Options, tt.wantRoles)
			}
			if tt.wantPills != nil && !reflect.DeepEqual(got.Pills, tt.wantPills) {
				t.Errorf("pills = %v, want %v", got.Pills, tt.wantPills)
			}
			if tt.wantSelects != nil && !reflect.DeepEqual(got.Selects, tt.wantSelects) {
				t.Errorf("selector values = %v, want %v", got.Selects, tt.wantSelects)
			}
			switch {
			case tt.wantRefused == "" && !got.Published:
				t.Errorf("publish was refused: %v", got.Refused)
			case tt.wantRefused != "" && (got.Published || len(got.Refused) != 1 || got.Refused[0] != tt.wantRefused):
				t.Errorf("publish = %v, refused %v, want it refused with %q", got.Published, got.Refused, tt.wantRefused)
			}
			if !tt.validate && tt.wantInvalid == "" {
				return
			}
			manifestPath := filepath.Join(t.TempDir(), "goworker.yaml")
			if err := os.WriteFile(manifestPath, got.Config, 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := exec.CommandContext(t.Context(), binary, "config", "validate", manifestPath).CombinedOutput()
			switch {
			case tt.wantInvalid != "" && (err == nil || !strings.Contains(string(out), tt.wantInvalid)):
				t.Errorf("config validate = %v: %s, want it to refuse %q", err, out, tt.wantInvalid)
			case tt.wantInvalid == "" && (err != nil || strings.Contains(string(out), "warning")):
				t.Errorf("config validate: %v: %s", err, out)
			}
		})
	}
}

// TestDocumentTemplatesPublishAndDecide opens each template for documents as the picker does, in both
// languages, publishes it without a change and tries its decision with the real program.
func TestDocumentTemplatesPublishAndDecide(t *testing.T) {
	t.Parallel()
	binary := buildGoworker(t)
	texts := catalogs(t)
	// A value of each try is the one of the field that the decision reads; empty is a missing one.
	tests := []struct {
		kind, lang, workflow, decision string
		paths                          map[string]string
	}{
		{"invoice", "en", "check-invoice", "is-it-large", map[string]string{"1000.01": "large-invoice", "1000": "else", "": ""}},
		{"invoice", "es", "controlar-factura", "es-grande", map[string]string{"6000": "factura-grande", "12.50": "else", "": ""}},
		{"contract", "en", "review-contract", "is-it-large", map[string]string{"10001": "large-contract", "10000": "else", "": ""}},
		{"contract", "es", "revisar-contrato", "es-grande", map[string]string{"10001": "contrato-grande", "9999.99": "else", "": ""}},
		{"mail", "en", "answer-mail", "kind-of-mail", map[string]string{"Automatic reply": "automatic-reply", "Complaint": "complaint", "Question": "question", "": ""}},
		{"mail", "es", "responder-mail", "tipo-de-mail", map[string]string{"Respuesta automática": "respuesta-automatica", "Reclamo": "reclamo", "Consulta": "consulta", "": ""}},
	}
	for _, tt := range tests {
		t.Run(tt.kind+" "+tt.lang, func(t *testing.T) {
			t.Parallel()
			text, err := json.Marshal(texts[tt.lang])
			if err != nil {
				t.Fatal(err)
			}
			got := runEditor(t, "", "", fmt.Sprintf(`
const text = %s;
view.t = (key) => { if (!text[key]) throw new Error("no text for " + key); return text[key]; };
Object.assign(state, view.buildInitialEditorState("", %q, null));`, text, tt.kind))
			if !got.Published {
				t.Fatalf("publish was refused: %v", got.Refused)
			}
			manifest := filepath.Join(t.TempDir(), "goworker.yaml")
			if err := os.WriteFile(manifest, got.Config, 0o600); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.CommandContext(t.Context(), binary, "config", "validate", manifest).CombinedOutput(); err != nil || strings.Contains(string(out), "warning") {
				t.Fatalf("config validate: %v: %s", err, out)
			}
			var config struct {
				Profiles  map[string]struct{ Access string }
				Workflows map[string]struct {
					Steps []struct {
						Profile string
						Paths   []struct {
							Rules []struct{ Field string }
						}
					}
				}
			}
			if err := json.Unmarshal(got.Config, &config); err != nil {
				t.Fatal(err)
			}
			steps := config.Workflows[tt.workflow].Steps
			if len(steps) != 3 {
				t.Fatalf("workflow %q has %d steps, want 3", tt.workflow, len(steps))
			}
			if access := config.Profiles[steps[0].Profile].Access; access != "read_only" {
				t.Errorf("the reader has access %q, want read_only", access)
			}
			for value, want := range tt.paths {
				values := map[string]any{}
				if value != "" {
					field := steps[1].Paths[0].Rules[0].Field
					values[field] = value
					if tt.kind != "mail" {
						values[field] = json.Number(value)
					}
				}
				input, err := json.Marshal(values)
				if err != nil {
					t.Fatal(err)
				}
				out, err := exec.CommandContext(t.Context(), binary, "config", "try", manifest, tt.workflow, tt.decision, "--values", string(input)).CombinedOutput()
				if err != nil {
					t.Fatalf("config try %s: %v: %s", input, err, out)
				}
				var taken struct {
					Path    string
					Missing []string
				}
				if err = json.Unmarshal(out, &taken); err != nil {
					t.Fatal(err)
				}
				// Without the value the task waits for the person.
				if value == "" {
					if taken.Path != "" || len(taken.Missing) != 1 {
						t.Errorf("try %s = %s, want no path and the value missing", input, out)
					}
				} else if taken.Path != want || len(taken.Missing) > 0 {
					t.Errorf("try %s = %s, want path %q", input, out, want)
				}
			}
		})
	}
}
