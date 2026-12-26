package manifest

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows/authority"
)

func TestTeamValidAndSharedProfile(t *testing.T) {
	data := []byte(`{
		"apiVersion": "goworker/v1",
		"projects": {"app": {"root": "/work/app"}},
		"tools": [{"name":"task.submit","kind":"hub","workflows":["wf"]}],
		"profiles": {"dev": {"adapter": "fake", "access": "edit", "tools": ["task.submit"]}, "worker": {"adapter": "fake"}},
		"team": {
			"ada": {"profile": "dev", "role": "Engineer", "description": "Builds features."},
			"grace": {"profile": "dev", "role": "Reviewer", "description": "Checks changes.", "max_parallel": 8}
		},
		"workflows": {"wf": {"projects": ["app"], "steps": [{"id": "s1", "type": "agent", "profile": "worker"}, {"id": "gate", "type": "approval", "of": ["s1"]}]}}
	}`)
	cat, snap, err := ParseSnapshot(data, testAdapters)
	if err != nil {
		t.Fatalf("ParseSnapshot: %v", err)
	}
	if len(cat.Team) != 2 {
		t.Fatalf("team len = %d, want 2", len(cat.Team))
	}
	if cat.Team["ada"].Profile != "dev" || cat.Team["grace"].Profile != "dev" {
		t.Fatalf("expected shared profile dev, got %+v", cat.Team)
	}
	if cat.Team["ada"].MaxParallel != 1 || cat.Team["grace"].MaxParallel != 8 {
		t.Fatalf("parallel limits = %+v", cat.Team)
	}
	if !bytes.Contains(snap, []byte(`"team"`)) || !bytes.Contains(snap, []byte(`"ada"`)) {
		t.Fatalf("snapshot missing team section: %s", snap)
	}
}

func TestTeamValidationErrors(t *testing.T) {
	longDesc := strings.Repeat("a", MaxTeamDescriptionChars+1)
	longRole := strings.Repeat("r", MaxTeamRoleChars+1)
	cases := []struct {
		name     string
		teamJSON string
		wantCode string
		wantPath string
	}{
		{
			name:     "unknown profile",
			teamJSON: `{"ada": {"profile": "missing", "role": "Dev", "description": "Writes code."}}`,
			wantCode: CodeUnknownProfile,
			wantPath: "team.ada.profile",
		},
		{
			name:     "bad name uppercase",
			teamJSON: `{"Ada": {"profile": "dev", "role": "Dev", "description": "Writes code."}}`,
			wantCode: CodeInvalidID,
			wantPath: "team.Ada",
		},
		{
			name:     "bad name underscore",
			teamJSON: `{"lead_dev": {"profile": "dev", "role": "Dev", "description": "Writes code."}}`,
			wantCode: CodeInvalidID,
			wantPath: "team.lead_dev",
		},
		{
			name:     "bad name leading digit",
			teamJSON: `{"1dev": {"profile": "dev", "role": "Dev", "description": "Writes code."}}`,
			wantCode: CodeInvalidID,
			wantPath: "team.1dev",
		},
		{
			name:     "bad name too long",
			teamJSON: `{"` + strings.Repeat("a", 33) + `": {"profile": "dev", "role": "Dev", "description": "Writes code."}}`,
			wantCode: CodeInvalidID,
			wantPath: "team." + strings.Repeat("a", 33),
		},
		{
			name:     "long description",
			teamJSON: `{"ada": {"profile": "dev", "role": "Dev", "description": "` + longDesc + `"}}`,
			wantCode: CodeTooLarge,
			wantPath: "team.ada.description",
		},
		{
			name:     "multiline description",
			teamJSON: `{"ada": {"profile": "dev", "role": "Dev", "description": "line one\nline two"}}`,
			wantCode: CodeInvalidValue,
			wantPath: "team.ada.description",
		},
		{
			name:     "long role",
			teamJSON: `{"ada": {"profile": "dev", "role": "` + longRole + `", "description": "Writes code."}}`,
			wantCode: CodeTooLarge,
			wantPath: "team.ada.role",
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			data := []byte(`{
				"apiVersion": "goworker/v1",
				"projects": {"app": {"root": "/work/app"}},
				"profiles": {"dev": {"adapter": "fake", "access": "read_only"}},
				"team": ` + tt.teamJSON + `,
				"workflows": {"wf": {"projects": ["app"], "steps": [{"id": "s1", "type": "agent", "profile": "dev"}]}}
			}`)
			_, err := Parse(data, testAdapters)
			if err == nil {
				t.Fatalf("expected error %s at %s, got nil", tt.wantCode, tt.wantPath)
			}
			var errs Errors
			if !errors.As(err, &errs) {
				t.Fatalf("unexpected error type %T: %v", err, err)
			}
			found := false
			for _, e := range errs {
				if e.Code == tt.wantCode && e.Path == tt.wantPath {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("errors = %v, want %s at %s", errs, tt.wantCode, tt.wantPath)
			}
		})
	}
}

func TestTeamDoesNotChangeAuthorityHashWithoutRoleSteps(t *testing.T) {
	beforeJSON := []byte(`{
		"apiVersion": "goworker/v1",
		"projects": {"app": {"root": "/work/app"}},
		"tools": [{"name":"task.submit","kind":"hub","workflows":["wf"]}],
		"profiles": {"dev": {"adapter": "fake"}, "coord": {"adapter": "fake", "tools":["task.submit"]}},
		"workflows": {"wf": {"projects": ["app"], "steps": [{"id": "s1", "type": "agent", "profile": "dev"}, {"id": "gate", "type": "approval", "of": ["s1"]}]}}
	}`)
	afterJSON := []byte(`{
		"apiVersion": "goworker/v1",
		"projects": {"app": {"root": "/work/app"}},
		"tools": [{"name":"task.submit","kind":"hub","workflows":["wf"]}],
		"profiles": {"dev": {"adapter": "fake"}, "coord": {"adapter": "fake", "tools":["task.submit"]}},
		"team": {
			"ada": {"profile": "coord", "role": "Coordinator", "description": "Queues work.", "max_parallel": 2}
		},
		"workflows": {"wf": {"projects": ["app"], "steps": [{"id": "s1", "type": "agent", "profile": "dev"}, {"id": "gate", "type": "approval", "of": ["s1"]}]}}
	}`)
	before, err := Parse(beforeJSON, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	after, err := Parse(afterJSON, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	h1, ok := authority.Of(before, "app", "wf")
	if !ok {
		t.Fatal("missing authority before")
	}
	h2, ok := authority.Of(after, "app", "wf")
	if !ok {
		t.Fatal("missing authority after")
	}
	if h1 != h2 {
		t.Fatalf("authority hash changed after adding team: %s != %s", h1, h2)
	}
	if changes := authority.Changes(before, after); len(changes) != 0 {
		t.Fatalf("authority changes = %v, want empty", changes)
	}
}

func TestRoleAuthorityWithPublishedSnapshots(t *testing.T) {
	_, snapshot, err := ParseSnapshot([]byte(teamRoleManifest), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	prior, err := Parse(snapshot, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, old, new string
		changed        bool
	}{
		{"add editor", `"team":{`, `"team":{"sam-edit":{"profile":"fake-edit","role":"editor","description":"Edits."},`, true},
		{"rename reviewer", `"lin":`, `"lin-review":`, true},
		{"toggle cross provider", `"cross_provider":true`, `"cross_provider":false`, true},
		{"change reviewer limit", `"role":"reviewer","description":"Reviews."`, `"role":"reviewer","description":"Reviews.","max_parallel":2`, false},
		{"change unused role", `"role":"coordinator"`, `"role":"dispatcher"`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data := strings.Replace(teamRoleManifest, tt.old, tt.new, 1)
			if data == teamRoleManifest {
				t.Fatal("fixture was unchanged")
			}
			next, _, err := ParseSnapshot([]byte(data), testAdapters)
			if err != nil {
				t.Fatal(err)
			}
			var want []string
			if tt.changed {
				want = []string{"workflow/fix/app"}
			}
			if got := authority.Changes(prior, next); !slices.Equal(got, want) {
				t.Fatalf("authority changes = %v, want %v", got, want)
			}
		})
	}
}

func TestTeamWhereNobodyLaunchesTasksWarns(t *testing.T) {
	const alone = `{
		"apiVersion": "goworker/v1",
		"projects": {"app": {"root": "/work/app"}},
		"profiles": {"worker": {"adapter": "fake"}},
		"team": {"ada": {"profile": "worker", "role": "Implementer", "description": "Builds features."}},
		"workflows": {"wf": {"projects": ["app"], "steps": [{"id": "s1", "type": "agent", "profile": "worker"}, {"id": "gate", "type": "approval", "of": ["s1"]}]}}
	}`
	const warning = "nobody on the team can launch tasks, so goals go straight to a workflow: to change it, grant task.submit with workflows to the profile of a member"
	for _, tt := range []struct {
		name, base, old, new string
		warns                bool
	}{
		{"granted to a member", teamRoleManifest, "", "", false},
		{"no coordinator", alone, "", "", true},
		{"no team", alone, `"team": {"ada": {"profile": "worker", "role": "Implementer", "description": "Builds features."}},`, "", false},
		{"no workflows", alone, `"workflows": {"wf": {"projects": ["app"], "steps": [{"id": "s1", "type": "agent", "profile": "worker"}, {"id": "gate", "type": "approval", "of": ["s1"]}]}}`, `"workflows": {}`, false},
		{"grant belongs to a nonmember", teamRoleManifest, `"profile":"coord","role":"coordinator"`, `"profile":"fake-read","role":"coordinator"`, true},
		{"allowlist omitted", teamRoleManifest, `,"workflows":["fix"]`, "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data := strings.Replace(tt.base, tt.old, tt.new, 1)
			if tt.old != "" && data == tt.base {
				t.Fatal("fixture was unchanged")
			}
			cat, _, err := ParseSnapshot([]byte(data), testAdapters)
			if err != nil {
				t.Fatal(err)
			}
			if got := Warnings(cat); slices.Contains(got, warning) != tt.warns {
				t.Fatalf("warnings = %q, want the one about launching: %v", got, tt.warns)
			}
		})
	}
}

func validConfigFromJSON(t *testing.T, data string) configDTO {
	t.Helper()
	c, err := decode([]byte(data), formatJSON)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestTeamMemberParallelLimit(t *testing.T) {
	for _, limit := range []string{"-1", "0", "9", "1.5"} {
		t.Run(limit, func(t *testing.T) {
			data := strings.Replace(teamRoleManifest, `"description":"Queues work."`,
				`"description":"Queues work.","max_parallel":`+limit, 1)
			_, err := Parse([]byte(data), testAdapters)
			code, message := CodeInvalidValue, "from 1 to 8"
			if limit == "1.5" {
				code, message = CodeInvalidType, "integer"
			}
			requireManifestProblem(t, err, "team.pilot.max_parallel", code, message)
		})
	}
}

func TestUncheckedProjectWarnings(t *testing.T) {
	c := validConfig()
	editWorkflow(&c, func(w *Workflow) { w.Projects = append(w.Projects, "docs") })
	if err := c.Validate(testAdapters); err != nil {
		t.Fatal(err)
	}
	cat, err := c.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"workflow fix checks nothing on project docs, which has no check command"}
	if got := Warnings(cat); !slices.Equal(got, want) {
		t.Fatalf("warnings = %q", got)
	}
}

func TestMemberSizingWarnings(t *testing.T) {
	cat, _, err := ParseSnapshot([]byte(teamRoleManifest), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	// editor and reviewer members run role steps; the coordinator does not.
	want := []string{
		"the team can work on 4 tasks at once, but max_slots is 1: set max_slots to 4 or some members can stay idle",
		"the team can work on 4 tasks of project app at once, but its max_parallel is 1: set it to 4 or some members can stay idle",
	}
	if got := Warnings(cat); !slices.Equal(got, want) {
		t.Fatalf("warnings = %q", got)
	}
	sized := strings.Replace(teamRoleManifest, `"apiVersion":"goworker/v1",`, `"apiVersion":"goworker/v1","max_slots":4,`, 1)
	sized = strings.Replace(sized, `"root":"/work/app",`, `"root":"/work/app","max_parallel":4,`, 1)
	if cat, _, err = ParseSnapshot([]byte(sized), testAdapters); err != nil {
		t.Fatal(err)
	}
	if got := Warnings(cat); len(got) != 0 {
		t.Fatalf("warnings for sized limits = %q", got)
	}
	cat.Team["ada"] = workflows.TeamMember{Profile: "codex-edit", Role: "editor", MaxParallel: 2}
	if got := Warnings(cat); len(got) != 2 || !strings.Contains(got[0], "set max_slots to 5") {
		t.Fatalf("warnings after raising a member limit = %q", got)
	}
}

func TestTeamWithoutWorkflowsNeedsNoSubmitGrant(t *testing.T) {
	t.Parallel()
	data := []byte(`{
		"apiVersion":"goworker/v1",
		"profiles":{"worker":{"adapter":"fake"}},
		"team":{"ada":{"profile":"worker","role":"Implementer","description":"Implements changes."}}
	}`)
	cat, _, err := ParseSnapshot(data, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Team) != 1 || len(cat.Workflows) != 0 || len(cat.Profiles["worker"].Tools) != 0 {
		t.Fatalf("team without workflows = %+v", cat)
	}
	cfg := validConfigFromJSON(t, string(data))
	cfg.Team["ada"] = TeamMember{Profile: "missing"}
	requireManifestProblem(t, cfg.Validate(testAdapters), "team.ada.profile", CodeUnknownProfile, "")
}
