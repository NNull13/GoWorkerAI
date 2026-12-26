package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// onTerminal makes the command under test answer as on a terminal.
func onTerminal(t *testing.T) {
	t.Helper()
	saved := stdoutIsTerminal
	stdoutIsTerminal = func() bool { return true }
	t.Cleanup(func() { stdoutIsTerminal = saved })
}

const hubAnswer = `{"paused":false,"active_tasks":["t_0002"],"max_slots":3,"queued":1,"revision":"r1","held":[]}`

func TestAnswersAreTextOnlyForAPerson(t *testing.T) {
	c, _ := startRecordingDaemon(t, map[string]canned{"GET /hub": {body: hubAnswer}})
	run := func(args ...string) string {
		return string(captureRunStdout(t, func() error { return Run(t.Context(), Deps{}, c, args, "--state-dir /s ") }))
	}
	piped := run("status")
	var hub client.HubStatus
	if err := json.Unmarshal([]byte(piped), &hub); err != nil || hub.Queued != 1 {
		t.Fatalf("piped status = %q, %v", piped, err)
	}
	if got := run("status", "--json"); got != piped {
		t.Errorf("piped status --json = %q, want %q", got, piped)
	}
	onTerminal(t)
	if got := run("status", "--json"); got != piped {
		t.Errorf("status --json on a terminal = %q, want %q", got, piped)
	}
	if got, want := run("status"), "Daemon: running\nRunning: t_0002 (1 of 3 places)\nQueued: 1\n  goworker --state-dir /s next\n"; got != want {
		t.Errorf("status on a terminal = %q, want %q", got, want)
	}
}

// A command that has no JSON to give still refuses --json, and one that reads
// the flag itself gets it.
func TestJSONFlagStaysWithTheCommandsThatReadIt(t *testing.T) {
	t.Parallel()
	for _, args := range []string{"diff t_1 --json", "inbox --json", "config validate f --json", "token create ci --json", "version --json"} {
		if _, got := withOutput(t.Context(), strings.Fields(args), ""); strings.Join(got, " ") != args {
			t.Errorf("withOutput(%q) = %q", args, got)
		}
	}
	for _, args := range []string{"list --all", "token list", "doctor f"} {
		if _, got := withOutput(t.Context(), strings.Fields(args+" --json"), ""); strings.Join(got, " ") != args {
			t.Errorf("withOutput(%q --json) = %q", args, got)
		}
	}
}

func TestAnswerWithoutAViewIsIndentedJSON(t *testing.T) {
	t.Parallel()
	if got, want := (output{}).view(map[string]string{"key": "k"}), "{\n  \"key\": \"k\"\n}\n"; got != want {
		t.Errorf("view = %q, want %q", got, want)
	}
	if outputOf(context.Background()).text {
		t.Error("without a choice the answer is text")
	}
}
