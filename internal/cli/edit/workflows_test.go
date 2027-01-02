package edit

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func TestAddWorkflow(t *testing.T) {
	t.Parallel()
	d := readSample(t)
	if err := AddWorkflow(d, "sum", Document{}, changesOf(t, "inputs.text=string", "steps.write.role=Writer", "steps.write.prompt=Sum up")); err != nil {
		t.Fatal(err)
	}
	want := `{"inputs":{"text":{"max_bytes":8000,"type":"string"}},"projects":["app"],"steps":[{"id":"write","prompt":"Sum up","role":"Writer","type":"agent"}]}`
	if got := asJSON(t, at(d, "workflows", "sum")); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if err := AddWorkflow(d, "sum", Document{}, nil); err == nil {
		t.Error("added the same workflow twice")
	}
}

func TestRenameWorkflow(t *testing.T) {
	t.Parallel()
	d := readSample(t)
	if err := AddWorkflow(d, "split", Document{}, changesOf(t, "steps.send.type=workflow", "steps.send.workflow=fix")); err != nil {
		t.Fatal(err)
	}
	if err := SetTrigger(d, "then", true, nil, changesOf(t, "source=workflow", "after=fix", "workflow=split")); err != nil {
		t.Fatal(err)
	}
	if err := RenameWorkflow(d, "fix", "repair"); err != nil {
		t.Fatal(err)
	}
	if got := asJSON(t, d); strings.Contains(got, `"fix"`) || strings.Count(got, `"repair"`) != 5 {
		t.Errorf("after the rename: %s", got)
	}
	if err := RenameWorkflow(d, "repair", "split"); err == nil {
		t.Error("took the name of another workflow")
	}
}

func TestRemoveWorkflow(t *testing.T) {
	t.Parallel()
	d := readSample(t)
	triggers, err := RemoveWorkflow(d, "fix")
	if err != nil || !slices.Equal(triggers, []string{"night"}) {
		t.Fatalf("RemoveWorkflow = %q, %v; want the trigger night", triggers, err)
	}
	// Nobody can launch anything now, so the tool for it goes too.
	if got := asJSON(t, d); d["triggers"] != nil || d["workflows"] != nil || strings.Contains(got, "task.submit") {
		t.Errorf("after removing it: %s", got)
	}

	d = readSample(t)
	if err := AddWorkflow(d, "split", Document{}, changesOf(t, "steps.send.type=workflow", "steps.send.workflow=fix")); err != nil {
		t.Fatal(err)
	}
	if _, err := RemoveWorkflow(d, "fix"); err == nil || !strings.Contains(err.Error(), "gets work from split") {
		t.Errorf("removing a workflow in use = %v", err)
	}
}

var templates = fstest.MapFS{"make.yaml": {Data: []byte(`
profiles:
  maker: {adapter: fake, access: edit}
  reader: {adapter: fake, access: read_only}
workflows:
  make:
    description: Makes it
    projects: [example]
    steps:
      - {id: make, type: agent, profile: maker, allow_empty: true}
      - {id: read, type: agent, profile: reader}
      - {id: send, type: workflow, workflow: fix}
  fix:
    projects: [example]
    steps:
      - {id: look, type: agent, profile: reader}
`)}}

func TestTemplates(t *testing.T) {
	t.Parallel()
	list, err := Templates(templates)
	if err != nil || !slices.Equal(list, []Template{{Name: "make", Description: "Makes it"}}) {
		t.Errorf("Templates = %+v, %v", list, err)
	}
}

func TestAddTemplate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, by string
		want     string
		fix      string
	}{
		{
			name: "whoever fits each step",
			want: `[{"check":true,"id":"make","max_fix_attempts":2,"profile":"ana","type":"agent"},{"id":"read","profile":"rev","type":"agent"},{"id":"send","type":"workflow","workflow":"fix-2"}]`,
			fix:  `{"projects":["app"],"steps":[{"id":"look","profile":"rev","type":"agent"}]}`,
		},
		{
			name: "one member", by: "rev",
			want: `[{"id":"make","profile":"rev","type":"agent"},{"id":"read","profile":"rev","type":"agent"},{"id":"send","type":"workflow","workflow":"fix-2"}]`,
			fix:  `{"projects":["app"],"steps":[{"id":"look","profile":"rev","type":"agent"}]}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := readSample(t)
			if err := AddTemplate(d, templates, "make", "build", tt.by, changesOf(t, "description=Builds")); err != nil {
				t.Fatal(err)
			}
			if got := asJSON(t, at(d, "workflows", "build", "steps")); got != tt.want {
				t.Errorf("steps\ngot  %s\nwant %s", got, tt.want)
			}
			if got := asJSON(t, at(d, "workflows", "build", "description")); got != `"Builds"` {
				t.Errorf("description = %s", got)
			}
			if got := asJSON(t, at(d, "workflows", "fix-2")); got != tt.fix {
				t.Errorf("the workflow that it sends to\ngot  %s\nwant %s", got, tt.fix)
			}
		})
	}
	if err := AddTemplate(readSample(t), templates, "none", "x", "", nil); err == nil || !strings.Contains(err.Error(), "workflows templates") {
		t.Errorf("unknown template = %v", err)
	}
	if err := AddTemplate(Document{}, templates, "make", "x", "", nil); err == nil || !strings.Contains(err.Error(), "no members") {
		t.Errorf("without a team = %v", err)
	}
}

func TestSetTrigger(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, id   string
		isNew      bool
		definition Document
		args       []string
		want       string
		wantErr    string
	}{
		{
			name: "new", id: "day", isNew: true, args: []string{"source=schedule", "cron=0 9 * * *", "workflow=fix", "inputs.task=Say, hi"},
			want: `{"cron":"0 9 * * *","limits":{"max_open":1},"project":"app","source":"schedule","target":{"inputs":{"task":"Say, hi"},"workflow":"fix"}}`,
		},
		{
			name: "webhook", id: "hook", isNew: true, args: []string{"source=webhook", "workflow=fix"},
			want: `{"limits":{"max_per_day":20},"project":"app","source":"webhook","target":{"workflow":"fix"}}`,
		},
		{
			name: "change", id: "night", args: []string{"cron=0 4 * * *"},
			want: `{"cron":"0 4 * * *","project":"app","source":"schedule","target":{"inputs":{"task":"x"},"workflow":"fix"}}`,
		},
		{
			name: "whole definition", id: "night", definition: Document{"source": "webhook"}, args: []string{"workflow=fix"},
			want: `{"source":"webhook","target":{"workflow":"fix"}}`,
		},
		{name: "taken", id: "night", isNew: true, wantErr: "already a trigger night"},
		{name: "unknown", id: "day", args: []string{"cron=x"}, wantErr: "there is no trigger day; there is: night"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := readSample(t)
			err := SetTrigger(d, tt.id, tt.isNew, tt.definition, changesOf(t, tt.args...))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if got := asJSON(t, at(d, "triggers", tt.id)); err != nil || got != tt.want {
				t.Errorf("error = %v\ngot  %s\nwant %s", err, got, tt.want)
			}
		})
	}
}

func TestRemoveTrigger(t *testing.T) {
	t.Parallel()
	d := readSample(t)
	if err := RemoveTrigger(d, "night"); err != nil || d["triggers"] != nil {
		t.Errorf("triggers = %v, %v", d["triggers"], err)
	}
	if err := RemoveTrigger(d, "night"); err == nil {
		t.Error("removed a trigger that is not there")
	}
}
