package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// Saving a file with code keeps the examples and the rest of the tool.
func TestSaveFunctionFromCode(t *testing.T) {
	const kept = `{"name":"double","description":"Doubles it","language":"go","source":"old","outside":true,"examples":[{"input":{"n":1}}],"draft":false,"published":true}`
	c, seen := startRecordingDaemon(t, map[string]canned{
		"GET /functions":         {body: `{"functions":[` + kept + `],"languages":[]}`},
		"POST /functions/double": {body: kept},
		"POST /functions/other":  {body: kept},
	})
	dir := t.TempDir()
	for name, content := range map[string]string{"new.py": "code", "all.json": kept, "x.txt": "code"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name, file string
		want       client.FunctionDraft
	}{
		{"double", "new.py", client.FunctionDraft{Description: "Doubles it", Language: "python", Source: "code", Outside: true}},
		{"other", "new.py", client.FunctionDraft{Language: "python", Source: "code"}},
		{"double", "all.json", client.FunctionDraft{Description: "Doubles it", Language: "go", Source: "old", Outside: true}},
	} {
		if err := functionsCommand(t.Context(), c, []string{"save", tt.name, filepath.Join(dir, tt.file)}); err != nil {
			t.Fatalf("%s from %s: %v", tt.name, tt.file, err)
		}
		requests := seen()
		var got client.FunctionDraft
		if err := json.Unmarshal([]byte(requests[len(requests)-1].Body), &got); err != nil {
			t.Fatal(err)
		}
		if tt.name == "double" && len(got.Examples) != 1 {
			t.Errorf("%s lost the examples: %+v", tt.file, got)
		}
		if got.Description != tt.want.Description || got.Language != tt.want.Language || got.Source != tt.want.Source || got.Outside != tt.want.Outside {
			t.Errorf("%s from %s = %+v, want %+v", tt.name, tt.file, got, tt.want)
		}
	}
	if err := functionsCommand(t.Context(), c, []string{"save", "double", filepath.Join(dir, "x.txt")}); err == nil {
		t.Error("a file that is not code was saved")
	}
}
