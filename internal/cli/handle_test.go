package cli

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

func TestVisibleTasksHidesHandledUnlessAll(t *testing.T) {
	list := []client.Task{{ID: "t_0001"}, {ID: "t_0002", Handled: true}, {ID: "t_0003", Status: client.TaskFailed}}
	if got := visibleTasks(list, false); len(got) != 2 || got[0].ID != "t_0001" || got[1].ID != "t_0003" {
		t.Fatalf("open tasks = %+v", got)
	}
	if got := visibleTasks(list, true); len(got) != 3 {
		t.Fatalf("all tasks = %+v", got)
	}
	if got := visibleTasks([]client.Task{{Handled: true}}, false); got == nil || len(got) != 0 {
		t.Fatalf("empty result must be an empty list, got %#v", got)
	}
}

func TestHandleCommandRequiresATaskAndANote(t *testing.T) {
	for _, args := range [][]string{
		nil, {"--note", "x"}, {"t_0001"}, {"t_0001", "--note", " "}, {"t_0001", "--note", "x", "extra"},
		{"t_0001", "--bogus"},
	} {
		if err := handleTask(t.Context(), nil, args); ExitStatus(err) != 2 {
			t.Errorf("handle %q = %v, want usage error", args, err)
		}
	}
	long := make([]byte, client.MaxHandledNoteBytes+1)
	for i := range long {
		long[i] = 'x'
	}
	if err := handleTask(t.Context(), nil, []string{"t_0001", "--note", string(long)}); ExitStatus(err) != 2 {
		t.Errorf("long note = %v, want usage error", err)
	}
}

func TestListCommandRejectsBadArguments(t *testing.T) {
	for _, args := range [][]string{{"extra"}, {"--bogus"}, {"--before"}, {"--all", "extra"}} {
		if _, err := listTasks(t.Context(), nil, args); ExitStatus(err) != 2 {
			t.Errorf("list %q = %v, want usage error", args, err)
		}
	}
}

func TestWatchResultCoversRejected(t *testing.T) {
	if got := ExitStatus(WatchResult(client.Task{Status: client.TaskRejected, Reason: "no"})); got != 13 {
		t.Fatalf("rejected exit code = %d, want 13", got)
	}
}

// captureStdout returns what fn prints to os.Stdout.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	fn()
	os.Stdout = old
	w.Close()
	out, _ := io.ReadAll(r)
	return string(out)
}

func TestRunHandleThenListHidesAndAllIncludes(t *testing.T) {
	dir, err := os.MkdirTemp("", "gw")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	var mu sync.Mutex
	handled := map[string]string{}
	mux := http.NewServeMux()
	var before string
	mux.HandleFunc("GET /tasks", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		before = r.URL.Query().Get("before")
		list := []client.Task{{ID: "t_0001", Status: client.TaskFailed}, {ID: "t_0002", Status: client.TaskFailed}}
		for i := range list {
			_, list[i].Handled = handled[list[i].ID]
		}
		_ = json.NewEncoder(w).Encode(client.TaskPage{Tasks: list, Next: "t_0001"})
	})
	mux.HandleFunc("POST /tasks/{id}/handle", func(w http.ResponseWriter, r *http.Request) {
		var body client.HandleTaskRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Note == "" {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		mu.Lock()
		handled[r.PathValue("id")] = body.Note
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(client.Acceptance{Accepted: true})
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(listener) }()
	defer func() { _ = srv.Close() }()
	c := client.New(socket)
	ids := func(args ...string) []string {
		var page client.TaskPage
		out := captureStdout(t, func() {
			if err := Run(t.Context(), Deps{}, c, args, ""); err != nil {
				t.Fatalf("%v: %v", args, err)
			}
		})
		if err := json.Unmarshal([]byte(out), &page); err != nil {
			t.Fatalf("%v output %q: %v", args, out, err)
		}
		var got []string
		for _, task := range page.Tasks {
			got = append(got, task.ID)
		}
		return got
	}
	if got := ids("list"); len(got) != 2 {
		t.Fatalf("list before = %v", got)
	}
	var accepted client.Acceptance
	out := captureStdout(t, func() {
		if err := Run(t.Context(), Deps{}, c, []string{"handle", "t_0001", "--note", " fixed by hand "}, ""); err != nil {
			t.Fatal(err)
		}
	})
	if err := json.Unmarshal([]byte(out), &accepted); err != nil || !accepted.Accepted {
		t.Fatalf("handle output %q: %v", out, err)
	}
	if handled["t_0001"] != "fixed by hand" {
		t.Fatalf("daemon note = %q", handled["t_0001"])
	}
	boundary := strings.Repeat("x", client.MaxHandledNoteBytes)
	captureStdout(t, func() {
		if err := Run(t.Context(), Deps{}, c, []string{"handle", "t_0002", "--note", boundary}, ""); err != nil {
			t.Fatalf("500 bytes: %v", err)
		}
	})
	if err := Run(t.Context(), Deps{}, c, []string{"handle", "t_0002", "--note", boundary + " "}, ""); ExitStatus(err) != 2 {
		t.Fatalf("500 bytes plus a trailing space = %v, want usage error", err)
	}
	if err := Run(t.Context(), Deps{}, c, []string{"handle", "t_0002", "--note", strings.Repeat("é", 251)}, ""); ExitStatus(err) != 2 {
		t.Fatalf("502 multibyte bytes = %v, want usage error", err)
	}
	captureStdout(t, func() {
		if err := Run(t.Context(), Deps{}, c, []string{"handle", "t_0003", "--note", strings.Repeat("é", 250)}, ""); err != nil {
			t.Fatalf("500 multibyte bytes: %v", err)
		}
	})
	if handled["t_0002"] != boundary {
		t.Fatalf("boundary note length = %d", len(handled["t_0002"]))
	}
	if err := Run(t.Context(), Deps{}, c, []string{"handle", "t_0002", "--note", boundary + "y"}, ""); ExitStatus(err) != 2 {
		t.Fatalf("501 bytes = %v, want usage error", err)
	}
	if got := ids("list"); len(got) != 0 {
		t.Fatalf("list after both = %v", got)
	}
	delete(handled, "t_0002")
	if got := ids("list"); len(got) != 1 || got[0] != "t_0002" {
		t.Fatalf("list after = %v", got)
	}
	handled["t_0002"] = "x"
	if got := ids("list", "--all"); len(got) != 2 {
		t.Fatalf("list --all = %v", got)
	}
	if before != "" {
		t.Fatalf("list asked for tasks before %q, want the newest page", before)
	}
	ids("list", "--before", "t_0009")
	if before != "t_0009" {
		t.Fatalf("list --before asked for tasks before %q", before)
	}
}

func TestListFindsTheTaskOfACommit(t *testing.T) {
	branch, squashed := strings.Repeat("a", 40), strings.Repeat("b", 40)
	pages := map[string]client.TaskPage{
		"": {Tasks: []client.Task{{ID: "t_0003", Delivery: &client.Delivery{Commit: strings.Repeat("c", 40)}}, {ID: "t_0004"}}, Next: "t_0003"},
		"t_0003": {Tasks: []client.Task{{ID: "t_0001", Delivery: &client.Delivery{Commit: branch},
			Integration: &client.Integration{State: client.IntegrationDelivered, Commit: squashed}}, {ID: "t_0004"}}},
	}
	dir, err := os.MkdirTemp("", "gw")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(pages[r.URL.Query().Get("before")])
	})}
	go func() { _ = srv.Serve(listener) }()
	defer func() { _ = srv.Close() }()
	for _, tt := range []struct {
		name     string
		args     []string
		wantExit int
		want     string
	}{
		{"commit of the task branch", []string{"--commit", branch}, 0, "t_0001"},
		{"delivered commit, abbreviated", []string{"--commit", squashed[:7]}, 0, "t_0001"},
		{"newest page", []string{"--commit", "ccccccc"}, 0, "t_0003"},
		{"unknown commit", []string{"--commit", "ddddddd"}, 3, ""},
		{"too short", []string{"--commit", "aaaaaa"}, 2, ""},
		{"with another flag", []string{"--commit", branch, "--all"}, 2, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			page, err := listTasks(t.Context(), client.New(socket), tt.args)
			if got := exitCode(err); got != tt.wantExit {
				t.Fatalf("exit = %d (%v), want %d", got, err, tt.wantExit)
			}
			if tt.want != "" && (len(page.Tasks) != 1 || page.Tasks[0].ID != tt.want) {
				t.Errorf("tasks = %+v, want only %s", page.Tasks, tt.want)
			}
		})
	}
}

func TestTasksOfCommitPaging(t *testing.T) {
	commit := strings.Repeat("a", 40)
	page1 := `{"tasks":[{"id":"t_0003"}],"next":"t_0003"}`
	page2 := `{"tasks":[{"id":"t_0001","delivery":{"commit":"` + commit + `"}}]}`
	c, seen := startRecordingDaemon(t, map[string]canned{"GET /tasks": {body: page1, later: []canned{{body: page2}}}})
	page, err := tasksOfCommit(t.Context(), c, commit[:8])
	if err != nil || len(page.Tasks) != 1 || page.Tasks[0].ID != "t_0001" {
		t.Fatalf("tasks = %+v, %v, want only t_0001", page.Tasks, err)
	}
	want := []recorded{{Method: "GET", URI: "/tasks?limit=1000"}, {Method: "GET", URI: "/tasks?before=t_0003&limit=1000"}}
	if got := seen(); !slices.Equal(got, want) {
		t.Errorf("requests = %+v, want %+v", got, want)
	}
}

func TestTasksOfCommitErrors(t *testing.T) {
	tests := []struct {
		name     string
		commit   string
		answer   canned
		wantExit int
		wantText string
		wantReqs int
	}{
		{"too short, nothing asked", "abcdef", canned{body: `{"tasks":[]}`}, 2, "--commit needs at least 7 characters", 0},
		{"no task has it", "abcdef0", canned{body: `{"tasks":[{"id":"t_1"}]}`}, 3, "no task has commit abcdef0", 1},
		{"the daemon refuses", "abcdef0", errorAnswer(http.StatusForbidden, "SCOPE_DENIED", "not allowed"), 6, "SCOPE_DENIED: not allowed", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, seen := startRecordingDaemon(t, map[string]canned{"GET /tasks": tt.answer})
			_, err := tasksOfCommit(t.Context(), c, tt.commit)
			if err == nil || exitCode(err) != tt.wantExit || err.Error() != tt.wantText {
				t.Errorf("error = %v (exit %d), want %q with exit %d", err, exitCode(err), tt.wantText, tt.wantExit)
			}
			if len(seen()) != tt.wantReqs {
				t.Errorf("requests = %+v, want %d", seen(), tt.wantReqs)
			}
		})
	}
}

func TestWatchResultEscapesAgentText(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		reason string
		want   string
	}{
		{"plain", "check failed", "check failed"},
		{"escape sequence", "boom\x1b[2J", `boom\x1b[2J`},
		{"line breaks", "first\r\nsecond", "first\nsecond"},
		{"invalid utf-8", "bad \xff byte", `bad \xff byte`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := WatchResult(client.Task{Status: client.TaskFailed, Reason: tt.reason})
			if got := ErrorText(err); got != tt.want {
				t.Fatalf("message = %q, want %q", got, tt.want)
			}
			if ExitStatus(err) != 10 {
				t.Fatalf("exit status = %d, want 10", ExitStatus(err))
			}
		})
	}
}
