package manifest

import (
	"strings"
	"testing"
)

func TestMaxRevisions(t *testing.T) {
	for _, tt := range []struct {
		name, field, insertAfter, path, code, message string
	}{
		{"zero", "0", `"id": "review"`, "steps[2]", CodeInvalidValue, "from 1 to 5"},
		{"too many", "6", `"id": "review"`, "steps[2]", CodeInvalidValue, "from 1 to 5"},
		{"fraction", "1.5", `"id": "review"`, "steps[2]", CodeInvalidType, "integer"},
		{"agent step", "1", `"id": "implement"`, "steps[0]", CodeInvalidValue, "only valid on an approval step"},
		{"check step", "1", `"id": "test"`, "steps[1]", CodeInvalidValue, "only valid on an approval step"},
		{"valid", "5", `"id": "review"`, "", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data := strings.Replace(specJSON, tt.insertAfter, tt.insertAfter+`, "max_revisions": `+tt.field, 1)
			cat, _, err := ParseSnapshot([]byte(data), testAdapters)
			if tt.code == "" {
				if err != nil || cat.Workflows["fix"].Steps[2].MaxRevisions != 5 {
					t.Fatalf("catalog = %+v, %v", cat, err)
				}
				return
			}
			if problems, ok := err.(Errors); ok {
				for _, problem := range problems {
					if problem.Path == "workflows.fix."+tt.path+".max_revisions" &&
						problem.Code == tt.code && strings.Contains(problem.Message, tt.message) {
						return
					}
				}
			}
			t.Fatalf("error = %v, want %s at %s containing %q", err, tt.code, tt.path, tt.message)
		})
	}
}

func TestMaxRevisionsDefaultsToUnset(t *testing.T) {
	cat, _, err := ParseSnapshot([]byte(specJSON), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	if step := cat.Workflows["fix"].Steps[2]; step.MaxRevisions != 0 || step.RevisionLimit() != 2 {
		t.Fatalf("approval step = %+v", step)
	}
}

func TestMaxRevisionsYAML(t *testing.T) {
	manifest := strings.Replace(specYAML, "of: [implement, test]}", "of: [implement, test], max_revisions: 3}", 1)
	path := writeFile(t, t.TempDir(), "valid.yaml", manifest)
	snapshot, err := LoadSnapshot(path, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	cat, err := Parse(snapshot, testAdapters)
	if err != nil || cat.Workflows["fix"].Steps[2].RevisionLimit() != 3 {
		t.Fatalf("catalog = %+v, %v", cat, err)
	}
}

func TestFreshSessionManifest(t *testing.T) {
	data := strings.Replace(specJSON, `"id": "implement"`, `"id": "implement", "fresh_session": true`, 1)
	data = strings.Replace(data, `"workflows": {"fix": {`, `"workflows": {"fix": {"fresh_session": true,`, 1)
	cat, _, err := ParseSnapshot([]byte(data), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	w := cat.Workflows["fix"]
	if !w.FreshSession || !w.Steps[0].FreshSession {
		t.Fatalf("workflow = %+v", w)
	}
	for _, tc := range []struct{ id, path string }{{"test", "steps[1]"}, {"review", "steps[2]"}} {
		data := strings.Replace(specJSON, `"id": "`+tc.id+`"`, `"id": "`+tc.id+`", "fresh_session": false`, 1)
		_, _, err := ParseSnapshot([]byte(data), testAdapters)
		found := false
		if problems, ok := err.(Errors); ok {
			for _, p := range problems {
				if p.Path == "workflows.fix."+tc.path+".fresh_session" && p.Code == CodeInvalidValue {
					found = true
				}
			}
		}
		if !found {
			t.Fatalf("%s: %v", tc.id, err)
		}
	}
}
