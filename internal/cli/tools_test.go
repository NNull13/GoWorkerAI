package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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

func TestConnectionsCommand(t *testing.T) {
	daemon := &publishingDaemon{trial: canned{body: `{"command":"/usr/bin/notes","tools":[{"name":"read","read_only":true},{"name":"write"}]}`}}
	c := daemon.start(t)
	run(t, c, "projects", "add", newRepository(t, "app"))
	run(t, c, "team", "add", "ana", "role=Writer", "provider=fake")

	typeIn(t, "k3y\n")
	out := run(t, c, "connections", "add", "command", "notes", "command=notes serve", "variable=KEY", "--key", "--to", "ana")
	if daemon.secrets["notes"] != "k3y" || daemon.tried.Secrets["notes"] != "k3y" || strings.Contains(out+string(daemon.config), "k3y") {
		t.Errorf("the key was kept as %q and tried as %q; the command printed %s", daemon.secrets, daemon.tried.Secrets, out)
	}
	out = run(t, c, "connections", "list")
	for _, want := range []string{`"command":"/usr/bin/notes"`, `"args":["serve"]`, `"expose":["read"]`, `"members":["ana"]`, `"KEY":"secret:notes"`} {
		if !strings.Contains(out, want) {
			t.Errorf("connections list = %s, want %s", out, want)
		}
	}
	run(t, c, "connections", "set", "notes", "expose+=write")
	if out := run(t, c, "connections", "show", "notes"); !strings.Contains(out, `"expose":["read","write"]`) {
		t.Errorf("connections show = %s", out)
	}
	if out := run(t, c, "connections", "try", "notes"); !strings.Contains(out, `"name":"write"`) {
		t.Errorf("connections try = %s", out)
	}

	typeIn(t, "new\n")
	if out := run(t, c, "connections", "set", "notes", "--key"); daemon.secrets["notes"] != "new" || !strings.Contains(out, `"key":"notes"`) {
		t.Errorf("a new key = %s, kept %q", out, daemon.secrets["notes"])
	}

	// Saving a webhook sends nothing, because its trial is a message that people read.
	daemon.tried = client.TryToolRequest{}
	typeIn(t, "https://hooks.test/x\n")
	run(t, c, "connections", "add", "webhook", "channel", "description=Our channel")
	if daemon.tried.Tool != nil || daemon.secrets["channel"] != "https://hooks.test/x" {
		t.Errorf("the webhook was tried with %s and its address is %q", daemon.tried.Tool, daemon.secrets["channel"])
	}

	before := string(daemon.config)
	typeIn(t, "")
	refused(t, c, 2, "the key of github is missing", "connections", "add", "github")
	refused(t, c, 2, "there is no connection of the kind zoom", "connections", "add", "zoom")
	refused(t, c, 2, "already a connection notes", "connections", "add", "docs", "notes")
	refused(t, c, 2, "goworker connections add KIND", "connections", "move", "notes")
	refused(t, c, 3, "there is no connection x", "connections", "try", "x")
	daemon.trial = errorAnswer(400, "INPUT_INVALID", "it does not accept the credential")
	refused(t, c, 2, "the connection docs does not work, so nothing changed", "connections", "add", "docs")
	if string(daemon.config) != before || daemon.secrets["docs"] != "" {
		t.Error("a connection that does not work was kept")
	}

	run(t, c, "connections", "remove", "notes")
	if strings.Contains(string(daemon.config), "notes") {
		t.Errorf("after removing it: %s", daemon.config)
	}
	if out := run(t, c, "connections", "kinds"); !strings.Contains(out, `"linear"`) {
		t.Errorf("connections kinds = %s", out)
	}
}

func TestSkillsCommand(t *testing.T) {
	daemon := &publishingDaemon{}
	c := daemon.start(t)
	run(t, c, "projects", "add", newRepository(t, "app"))
	run(t, c, "team", "add", "ana", "role=Writer", "provider=fake")
	dir := filepath.Join(t.TempDir(), "any-name")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	refused(t, c, 2, "a skill is a folder with a SKILL.md", "skills", "add", dir)
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: tidy\ndescription: Writes tidy text\n---\nBe tidy.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run(t, c, "skills", "add", dir)
	run(t, c, "team", "set", "ana", "skills+=tidy")
	if out := run(t, c, "skills", "list"); !strings.Contains(out, `{"name":"tidy","description":"Writes tidy text","members":["ana"]}`) {
		t.Errorf("skills list = %s", out)
	}
	run(t, c, "skills", "remove", "tidy")
	if strings.Contains(string(daemon.config), "tidy") {
		t.Errorf("after removing it: %s", daemon.config)
	}
	refused(t, c, 2, "goworker skills list | add FOLDER", "skills", "add")
}
