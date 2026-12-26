package eval

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const minimalCase = "name: NAME\ninput: issue\ncheck: true\ntimeout: 1m\n"

func writeMinimalCases(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range names {
		writeFiles(t, dir, map[string]string{name + "/case.yaml": strings.Replace(minimalCase, "NAME", name, 1)})
	}
	return dir
}

func TestParseRun(t *testing.T) {
	t.Parallel()
	dir := writeMinimalCases(t, "a", "b", "c")
	opts, err := parseRun([]string{"flow", "--cases", dir, "--only", "c,a", "--repeat", "3", "--timeout", "5m", "--profile", "p", "--input", "brief"}, "/state")
	if err != nil {
		t.Fatal(err)
	}
	if len(opts.cases) != 2 || opts.cases[0].Name != "a" || opts.cases[1].Name != "c" || opts.repeat != 3 || opts.timeout != 5*time.Minute ||
		opts.label != "flow with p" || opts.out != filepath.FromSlash("/state/evals/results.jsonl") || opts.inputOf(opts.cases[0]) != "brief" {
		t.Errorf("options = %+v", opts)
	}
	for name, args := range map[string][]string{
		"no workflow":  nil,
		"flag first":   {"--profile", "p"},
		"unknown case": {"w", "--cases", dir, "--only", "a,z"},
		"no cases":     {"w", "--cases", t.TempDir()},
		"no runs":      {"w", "--cases", dir, "--repeat", "0"},
		"too many":     {"w", "--cases", dir, "--repeat", "1001"},
		"timeout":      {"w", "--cases", dir, "--timeout", "-1s"},
		"extra":        {"w", "--cases", dir, "more"},
	} {
		_, err := parseRun(args, "/state")
		var coded interface{ ExitCode() int }
		if !errors.As(err, &coded) || coded.ExitCode() != 2 {
			t.Errorf("%s: error = %v, want a usage error", name, err)
		}
	}
}

func TestCheckWorkflow(t *testing.T) {
	t.Parallel()
	steps := func(kinds ...workflows.StepKind) []workflows.Step {
		var out []workflows.Step
		for _, kind := range kinds {
			out = append(out, workflows.Step{Kind: kind})
		}
		return out
	}
	deliver := Case{Name: "c", Input: "issue", Expect: ExpectDeliver}
	hidden, stop := deliver, deliver
	hidden.hidden, stop.Expect = true, ExpectStop
	for _, tt := range []struct {
		name  string
		opts  runOptions
		c     Case
		steps []workflows.Step
		want  string
	}{
		{name: "check", c: deliver, steps: steps(workflows.StepAgent, workflows.StepCheck)},
		{name: "hidden tests", c: hidden, steps: steps(workflows.StepAgent)},
		{name: "nothing to score", c: deliver, steps: steps(workflows.StepAgent), want: "must contain a check step"},
		{name: "approval", c: hidden, steps: steps(workflows.StepApproval), want: "approval step"},
		{name: "accepted approval", opts: runOptions{approve: true}, c: hidden, steps: steps(workflows.StepApproval)},
		{name: "approval in a case that must stop", c: stop, steps: steps(workflows.StepApproval)},
		{name: "profile", opts: runOptions{profile: "x"}, c: hidden, want: "unknown profile"},
		{name: "input", opts: runOptions{input: "x"}, c: hidden, want: "no input x"},
		{name: "workflow", opts: runOptions{workflow: "x"}, c: hidden, want: "unknown workflow"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			catalog := workflows.Catalog{Workflows: map[string]workflows.Workflow{"w": {Steps: tt.steps, Inputs: []workflows.Input{{Name: "issue"}}}}}
			if tt.opts.workflow == "" {
				tt.opts.workflow = "w"
			}
			tt.opts.cases = []Case{tt.c}
			err := tt.opts.checkWorkflow(catalog)
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestOffline(t *testing.T) {
	t.Parallel()
	for command, want := range map[string]bool{"list": true, "report": true, "run": false} {
		if got := Offline([]string{command}); got != want {
			t.Errorf("Offline(%s) = %t", command, got)
		}
	}
	if Offline(nil) {
		t.Error("Offline of nothing = true")
	}
}

func TestRunRefusesUnknownCommands(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"other"}, {"list", "extra"}, {"report"}, {"report", "--bad"}} {
		var coded interface{ ExitCode() int }
		if err := Run(t.Context(), Deps{}, args, &bytes.Buffer{}); !errors.As(err, &coded) || coded.ExitCode() != 2 {
			t.Errorf("Run(%q) = %v, want a usage error", args, err)
		}
	}
}

func TestRedactorHidesThePathsOfTheMachine(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	redact := newRedactor(filepath.Join(home, "state"))
	if got := redact(home + "/state/workspaces/t_1/a.go and " + home + "/notes"); got != "STATE_DIR/workspaces/t_1/a.go and ~/notes" {
		t.Errorf("redacted = %q", got)
	}
}

func TestFileName(t *testing.T) {
	t.Parallel()
	if got := fileName("a b/../ñ_1"); got != "a-b-----_1" {
		t.Errorf("fileName = %q", got)
	}
}

// A run that was cut while its result was written leaves a line without its
// end. The next result must not be glued to it.
func TestOpenResultsKeepsEachResultOnItsOwnLine(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		file string
	}{
		{"new", ""},
		{"complete line", `{"case":"a","outcome":"correct"}` + "\n"},
		{"half-written line", `{"case":"a","outcome":"correct"}` + "\n" + `{"case":"x","outc`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "r.jsonl")
			writeFiles(t, filepath.Dir(path), map[string]string{"r.jsonl": tt.file})
			f, err := openResults(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString(`{"case":"b","outcome":"failed"}` + "\n"); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
			var last Result
			if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil || last.Case != "b" {
				t.Errorf("last line = %q (%v), want the result of b alone\nfile:\n%s", lines[len(lines)-1], err, data)
			}
			if tt.file != "" && !strings.HasPrefix(string(data), `{"case":"a","outcome":"correct"}`+"\n") {
				t.Errorf("the earlier result changed:\n%s", data)
			}
		})
	}
}

func TestEvalRequireIdleAcceptsRejectedHistory(t *testing.T) {
	dir, err := os.MkdirTemp("", "gwev")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix socket unavailable: %v", err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tasks":[{"id":"t_1","status":"rejected"},{"id":"t_2","status":"failed"}]}`))
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	c := client.New(sock)
	defer c.CloseIdleConnections()
	if err := requireIdle(t.Context(), c); err != nil {
		t.Fatalf("a rejected task must not block eval: %v", err)
	}
}

// serveStatus starts a daemon stand-in on a Unix socket that answers every
// request with status and body.
func serveStatus(t *testing.T, status int, body string) *client.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "gwev")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix socket unavailable: %v", err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	c := client.New(sock)
	t.Cleanup(c.CloseIdleConnections)
	return c
}
