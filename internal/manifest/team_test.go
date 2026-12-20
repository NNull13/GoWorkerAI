package manifest

import (
	"bytes"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/workflows"
)

func TestTeamValidAndSharedProfile(t *testing.T) {
	data := []byte(`{
		"apiVersion": "goworker/v1",
		"projects": {"app": {"root": "/work/app"}},
		"profiles": {"dev": {"adapter": "fake", "access": "edit"}},
		"team": {
			"ada": {"profile": "dev", "role": "Engineer", "description": "Builds features."},
			"grace": {"profile": "dev", "role": "Reviewer", "description": "Checks changes."}
		},
		"workflows": {"wf": {"projects": ["app"], "steps": [{"id": "s1", "type": "agent", "profile": "dev"}]}}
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
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte(`{
				"apiVersion": "goworker/v1",
				"projects": {"app": {"root": "/work/app"}},
				"profiles": {"dev": {"adapter": "fake", "access": "read_only"}},
				"team": ` + tc.teamJSON + `,
				"workflows": {"wf": {"projects": ["app"], "steps": [{"id": "s1", "type": "agent", "profile": "dev"}]}}
			}`)
			_, err := Parse(data, testAdapters)
			if err == nil {
				t.Fatalf("expected error %s at %s, got nil", tc.wantCode, tc.wantPath)
			}
			errs, ok := err.(Errors)
			if !ok {
				t.Fatalf("unexpected error type %T: %v", err, err)
			}
			found := false
			for _, e := range errs {
				if e.Code == tc.wantCode && e.Path == tc.wantPath {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("errors = %v, want %s at %s", errs, tc.wantCode, tc.wantPath)
			}
		})
	}
}

func TestTeamDoesNotChangeAuthorityHash(t *testing.T) {
	beforeJSON := []byte(`{
		"apiVersion": "goworker/v1",
		"projects": {"app": {"root": "/work/app"}},
		"profiles": {"dev": {"adapter": "fake", "access": "read_only"}},
		"workflows": {"wf": {"projects": ["app"], "steps": [{"id": "s1", "type": "agent", "profile": "dev"}]}}
	}`)
	afterJSON := []byte(`{
		"apiVersion": "goworker/v1",
		"projects": {"app": {"root": "/work/app"}},
		"profiles": {"dev": {"adapter": "fake", "access": "read_only"}},
		"team": {
			"ada": {"profile": "dev", "role": "Engineer", "description": "Implements changes."}
		},
		"workflows": {"wf": {"projects": ["app"], "steps": [{"id": "s1", "type": "agent", "profile": "dev"}]}}
	}`)
	before, err := Parse(beforeJSON, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	after, err := Parse(afterJSON, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	h1, ok := workflows.Authority(before, "app", "wf")
	if !ok {
		t.Fatal("missing authority before")
	}
	h2, ok := workflows.Authority(after, "app", "wf")
	if !ok {
		t.Fatal("missing authority after")
	}
	if h1 != h2 {
		t.Fatalf("authority hash changed after adding team: %s != %s", h1, h2)
	}
	if changes := workflows.AuthorityChanges(before, after); len(changes) != 0 {
		t.Fatalf("authority changes = %v, want empty", changes)
	}
}
