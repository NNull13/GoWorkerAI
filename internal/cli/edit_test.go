package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/examples"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
)

var editDeps = Deps{Adapters: manifest.Adapters{{Name: "fake"}}, Templates: examples.Manifests}

// run runs a command that must work and returns what it printed.
func run(t *testing.T, c *client.Client, args ...string) string {
	t.Helper()
	var err error
	out := captureStdout(t, func() { err = Run(t.Context(), editDeps, c, args, "") })
	if err != nil {
		t.Fatalf("%q: %v", args, err)
	}
	return out
}

// refused runs a command that must fail with an exit code and a text.
func refused(t *testing.T, c *client.Client, exit int, want string, args ...string) {
	t.Helper()
	var err error
	_ = captureStdout(t, func() { err = Run(t.Context(), editDeps, c, args, "") })
	if err == nil || ExitStatus(err) != exit || !strings.Contains(err.Error(), want) {
		t.Errorf("%q = %v (exit %d), want %q with exit %d", args, err, ExitStatus(err), want, exit)
	}
}

// newRepository makes a Git repository with a Go module.
func newRepository(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	return dir
}

// A whole team is made, changed and taken apart without a file.
func TestEditTheConfigurationFromNothing(t *testing.T) {
	daemon := &publishingDaemon{}
	c := daemon.start(t)
	app, web := newRepository(t, "app"), newRepository(t, "web")
	config := func(path ...string) string {
		t.Helper()
		var value any
		if err := json.Unmarshal(daemon.config, &value); err != nil {
			t.Fatal(err)
		}
		for _, name := range path {
			object, _ := value.(map[string]any)
			value = object[name]
		}
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	run(t, c, "projects", "add", app, "--dry-run")
	if daemon.config != nil {
		t.Fatal("--dry-run published")
	}
	run(t, c, "projects", "add", app)
	run(t, c, "team", "add", "ana", "role=Writer", "provider=fake", "access=edit")
	run(t, c, "team", "add", "rev", "--like", "ana", "role=Reviewer", "access=read_only")
	run(t, c, "workflows", "add", "--template", "make-and-review")
	typeIn(t, "Sum it up.\nIn one line.\n")
	run(t, c, "workflows", "add", "sum", "inputs.text=string", "steps.write.role=Writer", "steps.write.prompt=-")
	run(t, c, "projects", "add", web, "site")
	run(t, c, "triggers", "add", "night", "source=schedule", "cron=0 3 * * *", "workflow=sum", "project=app", "inputs.text=x")
	run(t, c, "config", "set", "max_slots=2")
	for _, tt := range []struct {
		path []string
		want string
	}{
		{[]string{"projects", "app", "check", "argv"}, `["go","test","./..."]`},
		{[]string{"team", "rev", "role"}, `"Reviewer"`},
		{[]string{"workflows", "sum", "steps"}, `[{"check":true,"id":"write","max_fix_attempts":2,"prompt":"Sum it up.\nIn one line.","role":"Writer","type":"agent"}]`},
		{[]string{"workflows", "make-and-review", "projects"}, `["app","site"]`},
		{[]string{"triggers", "night", "target", "workflow"}, `"sum"`},
		{[]string{"max_slots"}, `2`},
	} {
		if got := config(tt.path...); got != tt.want {
			t.Errorf("%q = %s, want %s", tt.path, got, tt.want)
		}
	}

	if out := run(t, c, "team", "set", "ana", "role=Writer"); !strings.Contains(out, `"unchanged":true`) {
		t.Errorf("a change that changes nothing = %s", out)
	}
	run(t, c, "workflows", "rename", "sum", "summary")
	run(t, c, "triggers", "set", "night", "cron=0 4 * * *")
	run(t, c, "projects", "set", "site", "check=make test")
	for _, tt := range []struct{ args, want string }{
		{"team show ana", `"adapter":"fake"`},
		{"workflows show summary", `"Sum it up.`},
		{"triggers show night", `"cron":"0 4 * * *"`},
		{"projects show site", `["make","test"]`},
		{"projects list", `"site"`},
		{"workflows templates", `"fix-issue"`},
	} {
		if out := run(t, c, strings.Fields(tt.args)...); !strings.Contains(out, tt.want) {
			t.Errorf("%s = %s, want %s", tt.args, out, tt.want)
		}
	}

	// What show prints is what --file takes.
	file := filepath.Join(t.TempDir(), "ana.json")
	if err := os.WriteFile(file, []byte(strings.Replace(run(t, c, "team", "show", "ana"), "Writer", "Author", 2)), 0o600); err != nil {
		t.Fatal(err)
	}
	run(t, c, "team", "add", "eva", "--file", file, "access=read_only")
	if got := config("team", "eva", "role"); got != `"Author"` {
		t.Errorf("the role of a member from a file = %s", got)
	}

	before := config()
	refused(t, c, 2, "nothing was published", "team", "set", "ana", "access=root")
	refused(t, c, 2, "there is no member bob; there is: ana, eva, rev", "team", "remove", "bob")
	refused(t, c, 2, "already a workflow summary", "workflows", "add", "summary", "steps.a.role=Writer")
	refused(t, c, 2, "say where it works with project=NAME: app, site", "triggers", "add", "day", "source=webhook", "workflow=summary")
	refused(t, c, 2, "needed by the trigger night", "projects", "remove", "app")
	refused(t, c, 3, "there is no trigger x", "triggers", "show", "x")
	refused(t, c, 2, "unknown option, or one without its value: --froce", "team", "set", "ana", "role=x", "--froce")
	refused(t, c, 2, "goworker team set NAME", "team", "move", "ana")
	refused(t, c, 2, "goworker config set", "config", "set")
	refused(t, c, 2, "goworker projects add FOLDER", "projects", "add")
	if config() != before {
		t.Error("a refused change was published")
	}

	if warning := captureStderr(t, func() { run(t, c, "workflows", "remove", "summary") }); !strings.Contains(warning, "its triggers go with it: night") {
		t.Errorf("removing a workflow with a trigger warned %q", warning)
	}
	run(t, c, "workflows", "remove", "make-and-review")
	run(t, c, "projects", "remove", "site")
	run(t, c, "team", "remove", "eva")
	if got := config("triggers") + config("team", "eva") + config("projects", "site"); got != "nullnullnull" {
		t.Errorf("what was removed is still there: %s", got)
	}
}

// Somebody else may publish while a person decides.
func TestEditRefusesAStaleConfiguration(t *testing.T) {
	daemon := &publishingDaemon{}
	c := daemon.start(t)
	run(t, c, "projects", "add", newRepository(t, "app"))
	e, err := openConfig(t.Context(), editDeps.Adapters, c)
	if err != nil {
		t.Fatal(err)
	}
	run(t, c, "config", "set", "max_slots=3")
	e.config["max_slots"] = json.Number("2")
	_ = captureStdout(t, func() { err = e.publish(t.Context(), editArgs{}, "") })
	if ExitStatus(err) != 4 {
		t.Errorf("publishing over another change = %v, want a conflict", err)
	}
}
