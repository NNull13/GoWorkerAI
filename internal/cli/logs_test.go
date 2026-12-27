package cli

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

func TestLogsCommandUsage(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		nil, {"--step", "implement"}, {"t_1", "t_2"}, {"t_1", "--round", "2"}, {"t_1", "--tail", "10"}, {"t_1", "--repair", "1"},
		{"t_1", "--step", "a", "--round", "-1"}, {"t_1", "--step", "a", "--tail", "-1"}, {"t_1", "--step", "a", "--repair", "-2"},
		{"t_1", "--bogus"},
	} {
		if err := runLogs(t.Context(), nil, args, &bytes.Buffer{}, &bytes.Buffer{}, false); ExitStatus(err) != 2 {
			t.Errorf("logs %q error = %v, want usage exit code", args, err)
		}
	}
}

// startLogsDaemon answers GET /tasks/t_1/logs and records its queries.
func startLogsDaemon(t *testing.T, truncated bool) (*client.Client, func() []string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "gw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	var (
		mu      sync.Mutex
		queries []string
	)
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /tasks/t_1/logs", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries = append(queries, r.URL.RawQuery)
		mu.Unlock()
		if !r.URL.Query().Has("step") {
			_ = json.NewEncoder(w).Encode(client.TaskLogList{Logs: []client.TaskLog{
				{Step: "implement", Round: 1, Kind: client.LogAgent, Size: 1234, At: at},
				{Step: "test", Round: 1, Repair: 1, Kind: client.LogCheck, Size: 7, At: at},
			}})
			return
		}
		_ = json.NewEncoder(w).Encode(client.TaskLogText{
			TaskLog: client.TaskLog{Step: "implement", Round: 1, Kind: client.LogAgent, Size: 1234, At: at},
			Text:    "line one\nline two\n", Truncated: truncated,
		})
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() { _ = srv.Close() })
	return client.New(socket), func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), queries...)
	}
}

func TestLogsCommandReadsALog(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		truncated bool
		wantQuery string
		wantOut   string
		wantNote  string
	}{
		{"step", []string{"t_1", "--step", "implement"}, false, "step=implement", "line one\nline two\n", ""},
		{"flags before the task", []string{"--step", "implement", "--round", "2", "--tail", "100", "t_1"}, false, "round=2&step=implement&tail=100", "line one\nline two\n", ""},
		{"repair", []string{"t_1", "--step", "test", "--repair", "0"}, false, "repair=0&step=test", "line one\nline two\n", ""},
		{"cut log", []string{"t_1", "--step", "implement"}, true, "step=implement", "line one\nline two\n", "log cut: showing the last 18 bytes of 1234"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, queries := startLogsDaemon(t, tt.truncated)
			var out, notes bytes.Buffer
			if err := runLogs(t.Context(), c, tt.args, &out, &notes, true); err != nil {
				t.Fatal(err)
			}
			if got := queries(); len(got) != 1 || got[0] != tt.wantQuery {
				t.Errorf("queries = %q, want %q", got, tt.wantQuery)
			}
			if out.String() != tt.wantOut {
				t.Errorf("stdout = %q, want %q", out.String(), tt.wantOut)
			}
			if tt.wantNote == "" && notes.Len() > 0 || !strings.Contains(notes.String(), tt.wantNote) {
				t.Errorf("stderr = %q, want %q", notes.String(), tt.wantNote)
			}
		})
	}
}

func TestLogsCommandListsAsTableOnATerminal(t *testing.T) {
	c, _ := startLogsDaemon(t, false)
	var out bytes.Buffer
	if err := runLogs(t.Context(), c, []string{"t_1"}, &out, &bytes.Buffer{}, true); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 || strings.Fields(lines[0])[0] != "STEP" || strings.Fields(lines[1])[0] != "implement" ||
		!strings.Contains(lines[2], "check") || !strings.Contains(lines[2], "7") {
		t.Fatalf("table = %q", out.String())
	}
}

func TestLogsCommandListsAsJSONOffATerminal(t *testing.T) {
	c, _ := startLogsDaemon(t, false)
	var out bytes.Buffer
	if err := runLogs(t.Context(), c, []string{"t_1"}, &out, &bytes.Buffer{}, false); err != nil {
		t.Fatal(err)
	}
	var list client.TaskLogList
	if err := json.Unmarshal(out.Bytes(), &list); err != nil || len(list.Logs) != 2 || list.Logs[1].Repair != 1 {
		t.Fatalf("output = %q, %v", out.String(), err)
	}
}

func TestWriteLogTable(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		logs []client.TaskLog
		want []string
	}{
		{"no logs", nil, []string{"No logs."}},
		{"rows", []client.TaskLog{
			{Step: "implement", Round: 2, Kind: client.LogAgent, Size: 1234, At: at},
			{Step: "test\x1b[2J", Round: 1, Repair: 1, Kind: client.LogCheck, Size: 7, At: at},
		}, []string{"STEP", "implement", `test\x1b[2J`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			if err := writeLogTable(&out, tt.logs); err != nil {
				t.Fatal(err)
			}
			for i, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
				if !strings.HasPrefix(line, tt.want[i]) {
					t.Errorf("line %d = %q, want prefix %q", i, line, tt.want[i])
				}
			}
			if strings.Contains(out.String(), "\x1b") {
				t.Errorf("table holds a control character: %q", out.String())
			}
		})
	}
}

const (
	logListAnswer = `{"logs":[{"step":"implement","round":1,"kind":"agent","size":1234,"at":"2026-12-01T10:00:00Z"}]}`
	logTextAnswer = `{"step":"implement","round":1,"kind":"agent","size":100,"at":"2026-12-01T10:00:00Z","text":"tail\n","truncated":true}`
)

// TestLogsCommandOnAPipe runs the command function as the CLI does: stdout is
// not a terminal here, so a list is JSON.
func TestLogsCommandOnAPipe(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		answer    canned
		wantReq   recorded
		wantOut   string
		wantNote  string
		wantExit  int
		wantError string
	}{
		{"list", []string{"t_1"}, canned{body: logListAnswer}, recorded{Method: "GET", URI: "/tasks/t_1/logs"},
			logListAnswer + "\n", "", 0, ""},
		{"empty list", []string{"t_1"}, canned{body: `{"logs":[]}`}, recorded{Method: "GET", URI: "/tasks/t_1/logs"},
			"{\"logs\":[]}\n", "", 0, ""},
		{"one log", []string{"t_1", "--step", "implement", "--round", "2", "--repair", "0", "--tail", "5"}, canned{body: logTextAnswer},
			recorded{Method: "GET", URI: "/tasks/t_1/logs?repair=0&round=2&step=implement&tail=5"},
			"tail\n", "log cut: showing the last 5 bytes of 100\n", 0, ""},
		{"unknown task", []string{"t_9"}, errorAnswer(http.StatusNotFound, "NOT_FOUND", "task not found"),
			recorded{Method: "GET", URI: "/tasks/t_9/logs"}, "", "", 3, "NOT_FOUND: task not found"},
		{"log not written yet", []string{"t_1", "--step", "test"}, errorAnswer(http.StatusConflict, "NO_LOG", "no log yet"),
			recorded{Method: "GET", URI: "/tasks/t_1/logs?step=test"}, "", "", 4, "NO_LOG: no log yet"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			route := "GET /tasks/" + tt.args[0] + "/logs"
			c, seen := startRecordingDaemon(t, map[string]canned{route: tt.answer})
			var err error
			var out string
			note := captureStderr(t, func() {
				out = captureStdout(t, func() { err = Run(t.Context(), Deps{}, c, append([]string{"logs"}, tt.args...), "") })
			})
			if got := exitCode(err); got != tt.wantExit {
				t.Fatalf("exit = %d (%v), want %d", got, err, tt.wantExit)
			}
			if tt.wantError != "" && err.Error() != tt.wantError {
				t.Errorf("error = %q, want %q", err, tt.wantError)
			}
			if got := seen(); !slices.Equal(got, []recorded{tt.wantReq}) {
				t.Errorf("requests = %+v, want %+v", got, tt.wantReq)
			}
			if out != tt.wantOut || note != tt.wantNote {
				t.Errorf("stdout = %q, stderr = %q, want %q and %q", out, note, tt.wantOut, tt.wantNote)
			}
		})
	}
}

func TestLogsCommandUsageLine(t *testing.T) {
	const wantLine = "usage: goworker logs TASK [--step ID [--round N] [--repair N] [--tail BYTES]]"
	for _, args := range [][]string{{"logs"}, {"logs", "t_1", "--tail", "9"}, {"logs", "t_1", "t_2"}, {"logs", "t_1", "--bogus"}} {
		c, seen := startRecordingDaemon(t, nil)
		err := Run(t.Context(), Deps{}, c, args, "")
		if err == nil || ExitStatus(err) != 2 || err.Error() != wantLine {
			t.Errorf("%q = %v, want exit 2 and %q", args, err, wantLine)
		}
		if len(seen()) != 0 {
			t.Errorf("%q sent %+v", args, seen())
		}
	}
}

func TestWriteLogTableExact(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	stamp := at.Local().Format(time.DateTime)
	tests := []struct {
		name string
		logs []client.TaskLog
		want string
	}{
		{"empty", nil, "No logs.\n"},
		{"rows", []client.TaskLog{
			{Step: "implement", Round: 2, Kind: client.LogAgent, Size: 1234, At: at},
			{Step: "test", Round: 1, Repair: 1, Kind: client.LogCheck, Size: 7, At: at},
		}, "STEP       ROUND  REPAIR  KIND   SIZE  TIME\n" +
			"implement  2      0       agent  1234  " + stamp + "\n" +
			"test       1      1       check  7     " + stamp + "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			if err := writeLogTable(&out, tt.logs); err != nil {
				t.Fatal(err)
			}
			if out.String() != tt.want {
				t.Errorf("table = %q, want %q", out.String(), tt.want)
			}
		})
	}
}
