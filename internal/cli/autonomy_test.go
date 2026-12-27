package cli

import (
	"net/http"
	"slices"
	"testing"
)

func TestAutonomyCommand(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		route   string
		answer  string
		wantReq recorded
		wantOut string
	}{
		{"pause", []string{"autonomy", "pause"}, "POST /autonomy/pause", `{"paused":true}`,
			recorded{Method: "POST", URI: "/autonomy/pause"}, "{\"paused\":true}\n"},
		{"pause with a reason", []string{"autonomy", "pause", "--reason", "deploy freeze; back at 9"}, "POST /autonomy/pause", `{"paused":true}`,
			recorded{Method: "POST", URI: "/autonomy/pause?reason=deploy+freeze%3B+back+at+9"}, "{\"paused\":true}\n"},
		{"resume", []string{"autonomy", "resume"}, "POST /autonomy/resume", `{"paused":false}`,
			recorded{Method: "POST", URI: "/autonomy/resume"}, "{\"paused\":false}\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, seen := startRecordingDaemon(t, map[string]canned{tt.route: {body: tt.answer}})
			var err error
			out := captureStdout(t, func() { err = Run(t.Context(), Deps{}, c, tt.args, "") })
			if err != nil {
				t.Fatal(err)
			}
			if got := seen(); !slices.Equal(got, []recorded{tt.wantReq}) {
				t.Errorf("requests = %+v, want %+v", got, tt.wantReq)
			}
			if out != tt.wantOut {
				t.Errorf("stdout = %q, want %q", out, tt.wantOut)
			}
		})
	}
}

func TestAutonomyCommandUsage(t *testing.T) {
	const wantLine = "usage: goworker autonomy pause [--reason REASON] | resume"
	for _, args := range [][]string{
		{"autonomy"}, {"autonomy", "bogus"}, {"autonomy", "pause", "extra"}, {"autonomy", "pause", "--reason"},
		{"autonomy", "pause", "--why", "x"}, {"autonomy", "pause", "--reason", "x", "y"}, {"autonomy", "resume", "now"},
	} {
		c, seen := startRecordingDaemon(t, nil)
		var err error
		out := captureStdout(t, func() { err = Run(t.Context(), Deps{}, c, args, "") })
		if ExitStatus(err) != 2 || err == nil || err.Error() != wantLine {
			t.Errorf("%q = %v (exit %d), want exit 2 and %q", args, err, ExitStatus(err), wantLine)
		}
		if out != "" || len(seen()) != 0 {
			t.Errorf("%q printed %q and sent %+v", args, out, seen())
		}
	}
}

func TestAutonomyCommandDaemonError(t *testing.T) {
	tests := []struct {
		name     string
		status   int
		code     string
		wantExit int
	}{
		{"conflict", http.StatusConflict, "AUTONOMY_BUSY", 4},
		{"forbidden", http.StatusForbidden, "SCOPE_DENIED", 6},
		{"bad reason", http.StatusBadRequest, "INVALID_REASON", 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := startRecordingDaemon(t, map[string]canned{"POST /autonomy/pause": errorAnswer(tt.status, tt.code, "refused")})
			var err error
			out := captureStdout(t, func() { err = Run(t.Context(), Deps{}, c, []string{"autonomy", "pause"}, "") })
			if err == nil || ExitStatus(err) != tt.wantExit || err.Error() != tt.code+": refused" {
				t.Errorf("error = %v (exit %d), want %q with exit %d", err, ExitStatus(err), tt.code+": refused", tt.wantExit)
			}
			if out != "" {
				t.Errorf("stdout = %q on an error", out)
			}
		})
	}
}
