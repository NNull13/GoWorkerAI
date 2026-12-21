package antigravity

import (
	"context"
	"encoding/json"
	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPoliciesAndArgv(t *testing.T) {
	for _, p := range Policies() {
		t.Run(p.Access+map[bool]string{true: "-network", false: "-offline"}[p.Network], func(t *testing.T) {
			flags, err := Flags(p.Access, p.Network)
			if err != nil {
				t.Fatal(err)
			}
			args, err := (&Agent{}).argv(agents.Step{Prompt: "secret", Model: "model", Access: p.Access, Network: p.Network, Session: "session"}, "/workspace", "/home/test", "/tmp/attempt", "/home/test/.local/bin/agy")
			if err != nil {
				t.Fatal(err)
			}
			if args[0] != "/usr/bin/sandbox-exec" || args[1] != "-p" || args[2] != profile(p.Access, "/home/test/.local/bin/agy", "/home/test") || strings.Contains(strings.Join(args, " "), "secret") {
				t.Fatal(args)
			}
			if !strings.Contains(strings.Join(flags, " "), "call_mcp_tool") {
				t.Fatal(flags)
			}
			if (p.Access == workflows.AccessReadOnly) == strings.Contains(args[2], "(allow file-write*\n  (subpath (param \"WORKSPACE\"))") {
				t.Fatal(args[2])
			}
			if (p.Access == workflows.AccessEditAndRun) != strings.Contains(args[2], "pseudo-tty") {
				t.Fatal(args[2])
			}
		})
	}
	if _, err := Flags(workflows.AccessEditAndRun, false); err == nil {
		t.Fatal("offline commands accepted")
	}
	if _, err := Flags("invalid", true); err == nil {
		t.Fatal("invalid access accepted")
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(promptMessage("hello")), &v); err != nil || v["event"] != "user" {
		t.Fatal(v, err)
	}
	if m := promptMessage("hello"); !strings.Contains(m, `"content":"hello"`) || !strings.HasSuffix(m, "\n") {
		t.Fatal(m)
	}
	if flags, _ := Flags(workflows.AccessReadOnly, true); !strings.Contains(strings.Join(flags, " "), `"mcp(*)","run_command","command(*)"`) {
		t.Fatal(flags)
	}
	// agy's web search cannot be removed, so network: false is refused at every level.
	for _, access := range []string{workflows.AccessReadOnly, workflows.AccessEdit, workflows.AccessEditAndRun} {
		if _, err := Flags(access, false); err == nil {
			t.Fatalf("%s with network false accepted", access)
		}
	}
	if flags, _ := Flags(workflows.AccessEditAndRun, true); !strings.Contains(strings.Join(flags, " "), `"allow":["command(*)"]`) {
		t.Fatal(flags)
	}
	if runtime.GOOS != "darwin" {
		if _, err := New(""); err == nil {
			t.Fatal("non-macOS accepted")
		}
	}
	if !inside("/tmp/a", "/tmp") || inside("/tmp-other/a", "/tmp") {
		t.Fatal("path containment")
	}
}

func TestRefusesTemporaryWorkspace(t *testing.T) {
	a := &Agent{}
	_, err := a.Run(context.Background(), agents.Step{Workspace: t.TempDir(), Prompt: "hello"}, nil)
	if err == nil || !strings.Contains(err.Error(), "system temporary directory") {
		t.Fatalf("got %v", err)
	}
}

func TestContinuationInvocation(t *testing.T) {
	const ws, home, attempt, exe = "/workspace", "/home/test", "/tmp/attempt", "/home/test/.local/bin/agy"
	const prompt = "Continue work.\n"
	step := agents.Step{Prompt: prompt, Model: "model", Access: workflows.AccessReadOnly, Network: true, PersistSession: true}
	base := []string{"/usr/bin/sandbox-exec", "-p", profile(step.Access, exe, home), "-D", "WORKSPACE=" + ws,
		"-D", "HOME=" + home, "-D", "TMP=" + attempt, exe, "--output-format", "stream-json", "--input-format",
		"stream-json", "--no-server", "--disable-slash-commands", "--model", "model"}
	flags, err := Flags(step.Access, step.Network)
	if err != nil {
		t.Fatal(err)
	}
	for _, session := range []string{"", "explicit-session"} {
		step.Session = session
		want := slices.Clone(base)
		if session != "" {
			want = append(want, "--conversation", session)
		}
		want = append(want, flags...)
		got, err := (&Agent{}).argv(step, ws, home, attempt, exe)
		if err != nil || !slices.Equal(want, got) {
			t.Fatalf("session %q: argv = %q, %v; want %q", session, got, err, want)
		}
	}
	wantStdin := `{"event":"user","message":{"content":"Continue work.\n","role":"user"}}` + "\n"
	if raw := promptMessage(prompt); raw != wantStdin {
		t.Fatalf("stdin = %q", raw)
	}
}

// TestLive runs one real agy turn through the sandbox. It never runs by
// default: set GOWORKER_AGY_LIVE=1 and describe the step with GOWORKER_AGY_*.
func TestLive(t *testing.T) {
	if os.Getenv("GOWORKER_AGY_LIVE") != "1" {
		t.Skip("set GOWORKER_AGY_LIVE=1 to run a real agy turn")
	}
	a, err := New("")
	if err != nil {
		t.Fatal(err)
	}
	step := agents.Step{
		Workspace: os.Getenv("GOWORKER_AGY_WORKSPACE"),
		Prompt:    os.Getenv("GOWORKER_AGY_PROMPT"),
		Model:     "gemini-4-hydrogen-low",
		Access:    os.Getenv("GOWORKER_AGY_ACCESS"),
		Network:   os.Getenv("GOWORKER_AGY_NETWORK") == "1",
		LogPath:   os.Getenv("GOWORKER_AGY_LOG"),
		Timeout:   120 * time.Second,
	}
	res, err := a.Run(context.Background(), step, func(e agents.Event) { t.Logf("event %+v", e) })
	t.Logf("result %+v err %v", res, err)
}
