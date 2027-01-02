package agentmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

type operatorFixture struct {
	c         *client.Client
	mu        sync.Mutex
	calls     []string
	bodies    map[string]string
	status    string
	tokenPath string
	// inbox is the body of GET /inbox, and approvals the body of GET /approvals.
	inbox, approvals string
}

// fixturePatch takes two parts: the first ends at the last whole line that fits.
var fixturePatch = strings.Repeat("+line\n", operatorDiffText/6+1)

const fixtureOperatorToken = "fixture-operator-token"

func (f *operatorFixture) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func newOperatorFixture(t *testing.T) *operatorFixture {
	t.Helper()
	dir, err := os.MkdirTemp("", "gwop")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	f := &operatorFixture{bodies: map[string]string{}, status: "running", tokenPath: client.OperatorTokenPath(dir), inbox: `{"items":[]}`, approvals: `{"approvals":[]}`}
	// Like the daemon, the fixture keeps an operator token next to the socket
	// and refuses mutations that do not carry it.
	if err := os.WriteFile(f.tokenPath, []byte(fixtureOperatorToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	task := func(id, status string) string {
		seq, _ := strconv.Atoi(strings.TrimPrefix(id, "t_"))
		return `{"id":"` + id + `","seq":` + strconv.Itoa(seq) + `,"workflow":"w","project":"p","inputs":{"summary":"do it"},"status":"` + status + `","step":1,"reason":"` + strings.Repeat("r", 400) + `"}`
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.calls = append(f.calls, r.Method+" "+r.URL.RequestURI())
		f.bodies[r.Method+" "+r.URL.Path] = string(body)
		status, inbox, approvals := f.status, f.inbox, f.approvals
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+fixtureOperatorToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"OPERATOR_TOKEN_REQUIRED","message":"this action needs the operator token"}`))
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /hub":
			_, _ = w.Write([]byte(`{"paused":false,"active_tasks":[],"max_slots":1,"queued":0,"revision":"r1"}`))
		case "GET /providers":
			_, _ = w.Write([]byte(`{"checked_at":"2026-12-21T00:00:00Z","providers":[]}`))
		case "GET /team":
			_, _ = w.Write([]byte(`{"members":[]}`))
		case "GET /triggers":
			_, _ = w.Write([]byte(`{"triggers":[{"id":"intake","source":"fire","events":[]}]}`))
		case "POST /triggers/intake/fire":
			_, _ = w.Write([]byte(task("t_new", "queued")))
		case "POST /tasks":
			_, _ = w.Write([]byte(task("t_new", "queued")))
		case "GET /tasks":
			// The newest finished tasks come first; t_1 is only on the older page.
			if r.URL.Query().Get("before") == "t_2" {
				_, _ = w.Write([]byte(`{"tasks":[` + task("t_1", "failed") + "]}"))
				break
			}
			_, _ = w.Write([]byte(`{"tasks":[` + task("t_2", "succeeded") + "," + task("t_3", "failed") + `],"next":"t_2"}`))
		case "GET /tasks/t_1", "GET /tasks/t_2":
			_, _ = w.Write([]byte(task(strings.TrimPrefix(r.URL.Path, "/tasks/"), "failed")))
		case "GET /workflows":
			_, _ = w.Write([]byte(`{"workflows":[{"name":"w","description":"Writes.","projects":["p"],"inputs":[],"returns":[],"actions":[]}]}`))
		case "GET /tasks/t_1/result":
			_, _ = w.Write([]byte(`{"task":"t_1","status":"succeeded","finished":true,"text":"` + strings.Repeat("x", operatorResultText+1) + `","changed_files":[],"actions":[]}`))
		case "POST /tasks/t_1/answer":
			_, _ = w.Write([]byte(task("t_1", "ready")))
		case "GET /tasks/t_1/report":
			_, _ = w.Write([]byte(`{"task":{"id":"t_1","workflow":"w","status":"failed"},"steps":[],"checks":[],"handoffs":[],"approvals":[],"out_of_scope":[],"totals":{"tasks":1},"tree_totals":{"tasks":1}}`))
		case "GET /tasks/t_1/diff":
			_ = json.NewEncoder(w).Encode(client.TaskDiff{Step: "implement", Patch: []byte(fixturePatch)})
		case "GET /tasks/t_1/logs":
			if r.URL.Query().Get("step") == "" {
				_, _ = w.Write([]byte(`{"logs":[{"step":"implement","round":1,"kind":"agent","size":9,"at":"2026-12-21T00:00:00Z"}]}`))
				break
			}
			_, _ = w.Write([]byte(`{"step":"implement","round":1,"kind":"agent","size":9,"at":"2026-12-21T00:00:00Z","text":"{}\n","truncated":false}`))
		case "GET /tasks/t_run":
			_, _ = w.Write([]byte(task("t_run", status)))
		case "GET /tasks/t_rej":
			_, _ = w.Write([]byte(task("t_rej", "rejected")))
		case "POST /tasks/t_held/repin":
			_, _ = w.Write([]byte(task("t_held", "ready")))
		case "GET /tasks/t_live":
			_, _ = w.Write([]byte(task("t_live", "running")))
		case "GET /tasks/t_1/events":
			var evs []string
			for i := 1; i <= 15; i++ {
				evs = append(evs, `{"seq":`+string(rune('0'+i%10))+`,"task_id":"t_1","kind":"k","step":0,"data":{},"at":"2026-12-21T00:00:00Z"}`)
			}
			_, _ = w.Write([]byte(`{"events":[` + strings.Join(evs, ",") + "]}"))
		case "GET /events":
			// A long poll with nothing new ends when the caller gives up.
			if r.URL.Query().Has("wait") {
				<-r.Context().Done()
			}
			_, _ = w.Write([]byte(`{"events":[],"next":0}`))
		case "GET /approvals":
			_, _ = w.Write([]byte(approvals))
		case "GET /inbox":
			_, _ = w.Write([]byte(inbox))
		case "GET /approvals/ap1":
			out, _ := json.Marshal(strings.Repeat("o", 5000))
			_, _ = w.Write([]byte(`{"id":"ap1","task_id":"t_1","attempt_id":"a","step":2,"hash":"H","subject":{"evidence":[{"step":"s","report":"rep","output":` + string(out) + `}]},"state":"pending","expires_at":"2026-12-21T00:00:00Z"}`))
		case "POST /approvals/ap1":
			_, _ = w.Write([]byte(`{"accepted":true}`))
		case "GET /usage":
			_, _ = w.Write([]byte(`{"days":3,"attempts":[],"totals":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"not_found","message":"nope"}`))
		}
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	f.c = client.New(sock)
	t.Cleanup(f.c.CloseIdleConnections)
	return f
}

// rpc sends one tools/call and returns the decoded result.
type toolResult struct {
	Text    string
	IsError bool
}

func (f *operatorFixture) call(t *testing.T, name, args string) toolResult {
	t.Helper()
	t.Setenv("GOWORKER_AGENT_TOKEN_FILE", "")
	in := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}` + "\n"
	var out bytes.Buffer
	if err := RunOperator(context.Background(), f.c, "", strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil || len(resp.Result.Content) != 1 {
		t.Fatalf("bad response %s: %v", out.String(), err)
	}
	return toolResult{Text: resp.Result.Content[0].Text, IsError: resp.Result.IsError}
}

func TestOperatorInitializeSendsInstructions(t *testing.T) {
	t.Setenv("GOWORKER_AGENT_TOKEN_FILE", "")
	const instructions = "Drive a task with goworker submit.\nNever approve for a person."
	in := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}` + "\n"
	var out bytes.Buffer
	if err := RunOperator(context.Background(), nil, instructions, strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Result struct {
			Instructions string `json:"instructions"`
			ServerInfo   struct {
				Name string `json:"name"`
			} `json:"serverInfo"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("bad response %s: %v", out.String(), err)
	}
	if resp.Result.Instructions != instructions || resp.Result.ServerInfo.Name != operatorServerName {
		t.Fatalf("initialize result = %+v, want instructions %q", resp.Result, instructions)
	}
}

func TestOperatorToolsList(t *testing.T) {
	t.Setenv("GOWORKER_AGENT_TOKEN_FILE", "")
	in := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}` + "\n" + `{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n"
	var out bytes.Buffer
	if err := RunOperator(context.Background(), nil, "", strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"goworker-operator"`) {
		t.Fatalf("unexpected output %s", out.String())
	}
	var list struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &list); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, tool := range list.Result.Tools {
		got = append(got, tool.Name)
	}
	want := "hub_status,inbox,next,team,workflows_list,triggers_list,trigger_run,task_submit,task_list,task_status,task_result,task_answer,task_report,task_diff,task_logs,task_wait,task_resubmit,task_repin,approvals_list,approval_show,approval_request_changes,usage"
	if strings.Join(got, ",") != want {
		t.Fatalf("tools = %v", got)
	}
}

func TestOperatorToolRouting(t *testing.T) {
	f := newOperatorFixture(t)

	if r := f.call(t, "hub_status", `{}`); r.IsError || !strings.Contains(r.Text, `"max_slots":1`) || !strings.Contains(r.Text, `"providers"`) {
		t.Fatalf("hub_status = %+v", r)
	}
	if seen := strings.Join(f.seen(), ";"); !strings.Contains(seen, "GET /providers") || strings.Contains(seen, "refresh") {
		t.Fatalf("providers must not probe: %s", seen)
	}
	if r := f.call(t, "team", `{}`); r.IsError || !strings.Contains(r.Text, "members") {
		t.Fatalf("team = %+v", r)
	}
	if r := f.call(t, "triggers_list", `{}`); r.IsError || !strings.Contains(r.Text, "intake") {
		t.Fatalf("triggers_list = %+v", r)
	}
	if r := f.call(t, "trigger_run", `{"id":"intake","request_id":"r-1","data":{"title":"hello"}}`); r.IsError || !strings.Contains(r.Text, "t_new") {
		t.Fatalf("trigger_run = %+v", r)
	}
	if body := f.bodies["POST /triggers/intake/fire"]; !strings.Contains(body, `"request_id":"r-1"`) || !strings.Contains(body, `"title":"hello"`) {
		t.Fatalf("trigger body %s", body)
	}
	if r := f.call(t, "task_submit", `{"workflow":"w","project":"p","inputs":{"a":1},"key":"k","base_task":"t_1"}`); r.IsError || !strings.Contains(r.Text, `"t_new"`) {
		t.Fatalf("task_submit = %+v", r)
	}
	if body := f.bodies["POST /tasks"]; !strings.Contains(body, `"key":"k"`) || !strings.Contains(body, `"a":1`) || !strings.Contains(body, `"base_task":"t_1"`) {
		t.Fatalf("submit body %s", body)
	}
	if r := f.call(t, "task_submit", `{"workflow":"w"}`); !r.IsError {
		t.Fatalf("submit without project must fail: %+v", r)
	}

	listed := f.call(t, "task_list", `{"status":"failed","limit":1}`)
	var list struct{ Tasks []taskSummary }
	if err := json.Unmarshal([]byte(listed.Text), &list); err != nil || len(list.Tasks) != 1 || list.Tasks[0].ID != "t_3" || list.Tasks[0].Summary != "do it" || len(list.Tasks[0].Reason) > operatorReasonLimit+4 {
		t.Fatalf("task_list = %+v %v", listed, list)
	}
	listed = f.call(t, "task_list", `{"status":"failed"}`)
	list.Tasks = nil
	if err := json.Unmarshal([]byte(listed.Text), &list); err != nil || len(list.Tasks) != 2 || list.Tasks[0].ID != "t_3" || list.Tasks[1].ID != "t_1" {
		t.Fatalf("task_list failed beyond the first page = %s %v", listed.Text, err)
	}
	if r := f.call(t, "task_list", `{}`); !strings.HasPrefix(r.Text, `{"tasks":[{"id":"t_3"`) {
		t.Fatalf("task_list newest first: %s", r.Text)
	}

	if r := f.call(t, "task_report", `{"id":"t_1"}`); r.IsError || !strings.Contains(r.Text, `"tree_totals"`) {
		t.Fatalf("task_report = %+v", r)
	}
	if r := f.call(t, "task_logs", `{"id":"t_1"}`); r.IsError || !strings.Contains(r.Text, `"logs":[{"step":"implement"`) {
		t.Fatalf("task_logs list = %+v", r)
	}
	for _, tail := range []string{``, `,"tail":99999999`, `,"tail":-5`} {
		before := len(f.seen())
		if r := f.call(t, "task_logs", `{"id":"t_1","step":"implement","round":1,"repair":0`+tail+`}`); r.IsError || !strings.Contains(r.Text, `"truncated":false`) {
			t.Fatalf("task_logs read = %+v", r)
		}
		if got := f.seen()[before]; got != "GET /tasks/t_1/logs?repair=0&round=1&step=implement&tail=16384" {
			t.Fatalf("task_logs request = %s, want the 16 KiB bound", got)
		}
	}
	if r := f.call(t, "task_logs", `{}`); !r.IsError {
		t.Fatalf("task_logs without id must fail: %+v", r)
	}
	shown := f.call(t, "task_status", `{"id":"t_1"}`)
	var st struct {
		Events []client.Event `json:"events"`
	}
	if err := json.Unmarshal([]byte(shown.Text), &st); err != nil || len(st.Events) != 10 || !strings.Contains(shown.Text, `"task"`) {
		t.Fatalf("task_status = %s %v", shown.Text, err)
	}

	if r := f.call(t, "workflows_list", `{}`); r.IsError || !strings.Contains(r.Text, `"description":"Writes."`) {
		t.Fatalf("workflows_list = %+v", r)
	}
	if r := f.call(t, "task_result", `{"id":"t_1"}`); r.IsError || !strings.Contains(r.Text, `"text_truncated":true`) || len(r.Text) > operatorResultText+1024 {
		t.Fatalf("task_result has %d bytes, error %t", len(r.Text), r.IsError)
	}
	if r := f.call(t, "task_answer", `{"id":"t_1","number":1,"answer":"order 812"}`); r.IsError || !strings.Contains(r.Text, `"ready"`) || f.bodies["POST /tasks/t_1/answer"] != `{"number":1,"answer":"order 812"}` {
		t.Fatalf("task_answer = %+v, sent %s", r, f.bodies["POST /tasks/t_1/answer"])
	}
	for _, args := range []string{`{}`, `{"id":"t_1","answer":"812"}`, `{"id":"t_1","number":1,"answer":" "}`} {
		if r := f.call(t, "task_answer", args); !r.IsError {
			t.Errorf("task_answer %s = %+v, want an error", args, r)
		}
	}

	if r := f.call(t, "task_resubmit", `{"id":"t_1"}`); r.IsError || !strings.Contains(r.Text, "t_new") {
		t.Fatalf("task_resubmit = %+v", r)
	}
	if r := f.call(t, "task_resubmit", `{"id":"t_rej"}`); r.IsError || !strings.Contains(r.Text, "t_new") {
		t.Fatalf("resubmit of rejected task = %+v", r)
	}
	if r := f.call(t, "task_resubmit", `{"id":"t_live"}`); !r.IsError || !strings.Contains(r.Text, "terminal") {
		t.Fatalf("resubmit of running task = %+v", r)
	}

	if r := f.call(t, "task_repin", `{"id":"t_held"}`); r.IsError || !strings.Contains(r.Text, `"ready"`) {
		t.Fatalf("task_repin = %+v", r)
	}

	if r := f.call(t, "approvals_list", `{}`); r.IsError || r.Text != `{"approvals":[]}` {
		t.Fatalf("approvals_list = %+v", r)
	}
	r := f.call(t, "approval_show", `{"id":"ap1"}`)
	var show struct {
		Hash     string `json:"hash"`
		Evidence []struct {
			Step, Output, Report string
		} `json:"evidence"`
	}
	if err := json.Unmarshal([]byte(r.Text), &show); err != nil || show.Hash != "H" || len(show.Evidence) != 1 || len(show.Evidence[0].Output) > operatorEvidenceCap+4 || show.Evidence[0].Report != "rep" {
		t.Fatalf("approval_show = %s %v", r.Text, err)
	}
	if r := f.call(t, "approval_request_changes", `{"id":"ap1","hash":"H","feedback":"fix it"}`); r.IsError {
		t.Fatalf("request_changes = %+v", r)
	}
	if body := f.bodies["POST /approvals/ap1"]; !strings.Contains(body, `"request_changes"`) || !strings.Contains(body, `"fix it"`) {
		t.Fatalf("decision body %s", body)
	}
	if r := f.call(t, "approval_request_changes", `{"id":"ap1","hash":"H","feedback":"`+strings.Repeat("x", operatorFeedbackCap+1)+`"}`); !r.IsError {
		t.Fatalf("oversized feedback accepted")
	}
	if r := f.call(t, "usage", `{"days":3}`); r.IsError || !strings.Contains(r.Text, `"days":3`) {
		t.Fatalf("usage = %+v", r)
	}
	if !strings.Contains(strings.Join(f.seen(), ";"), "GET /usage?days=3") {
		t.Fatalf("usage path: %v", f.seen())
	}
	if r := f.call(t, "usage", `{"days":91}`); !r.IsError {
		t.Fatalf("days 91 accepted")
	}
}

func TestOperatorMutationsCarryTheOperatorToken(t *testing.T) {
	f := newOperatorFixture(t)
	if r := f.call(t, "task_submit", `{"workflow":"w","project":"p","inputs":{}}`); r.IsError {
		t.Fatalf("task_submit with token = %+v", r)
	}
	if r := f.call(t, "approval_request_changes", `{"id":"ap1","hash":"H","feedback":"fix it"}`); r.IsError {
		t.Fatalf("request_changes with token = %+v", r)
	}
	if err := os.Remove(f.tokenPath); err != nil {
		t.Fatal(err)
	}
	if r := f.call(t, "task_submit", `{"workflow":"w","project":"p","inputs":{}}`); !r.IsError || !strings.Contains(r.Text, "OPERATOR_TOKEN_REQUIRED") {
		t.Fatalf("task_submit without token = %+v", r)
	}
	if r := f.call(t, "approval_request_changes", `{"id":"ap1","hash":"H","feedback":"fix it"}`); !r.IsError || !strings.Contains(r.Text, "OPERATOR_TOKEN_REQUIRED") {
		t.Fatalf("request_changes without token = %+v", r)
	}
	if r := f.call(t, "hub_status", `{}`); !r.IsError || !strings.Contains(r.Text, "OPERATOR_TOKEN_REQUIRED") {
		t.Fatalf("hub_status without token = %+v", r)
	}
}

func TestOperatorHumanOnlyTools(t *testing.T) {
	f := newOperatorFixture(t)
	for _, name := range []string{"approve", "reject", "deliver", "task_deliver", "cancel", "config_apply", "pause", "resume", "recover", "storage_prune", "service", "token_create", "token_revoke"} {
		r := f.call(t, name, `{"id":"ap1"}`)
		if !r.IsError || !strings.Contains(r.Text, "human-only") {
			t.Fatalf("%s = %+v", name, r)
		}
	}
	if r := f.call(t, "nope", `{}`); !r.IsError || strings.Contains(r.Text, "human-only") {
		t.Fatalf("unknown tool = %+v", r)
	}
	for _, c := range f.seen() {
		if strings.HasPrefix(c, "POST") {
			t.Fatalf("human-only call reached the daemon: %v", f.seen())
		}
	}
}

// TestOperatorExposesNoHumanDecision lists the operator tools and fails if one
// is named, or reaches the daemon, as a decision that belongs to a person:
// approving, rejecting, cancelling, delivering, tokens or configuration.
func TestOperatorExposesNoHumanDecision(t *testing.T) {
	forbidden := []string{"approve", "reject", "cancel", "deliver", "token", "config", "publish", "pause", "resume", "recover", "prune", "service"}
	args := map[string]string{
		"trigger_run":              `{"id":"intake","request_id":"r1"}`,
		"task_submit":              `{"workflow":"w","project":"p"}`,
		"task_wait":                `{"ids":["t_1"],"timeout_seconds":1}`,
		"task_logs":                `{"id":"t_1"}`,
		"approval_request_changes": `{"id":"ap1","hash":"H","feedback":"change it"}`,
	}
	f := newOperatorFixture(t)
	for _, tool := range operatorTools() {
		name := tool.def.Name
		for _, word := range forbidden {
			if strings.Contains(strings.ToLower(name), word) {
				t.Errorf("operator tool %q is named like a human decision (%s)", name, word)
			}
		}
		raw, ok := args[name]
		if !ok {
			raw = `{"id":"t_1"}`
		}
		f.call(t, name, raw)
	}
	for _, c := range f.seen() {
		path := strings.ToLower(c)
		for _, word := range forbidden {
			if strings.Contains(path, word) {
				t.Errorf("an operator tool reached %q (%s)", c, word)
			}
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if body := f.bodies["POST /approvals/ap1"]; !strings.Contains(body, `"request_changes"`) || strings.Contains(body, `"approve"`) || strings.Contains(body, `"reject"`) {
		t.Errorf("approval_request_changes sent %q, want only a request for changes", body)
	}
	for key := range f.bodies {
		if strings.HasPrefix(key, "POST ") && key != "POST /approvals/ap1" && key != "POST /tasks" && key != "POST /triggers/intake/fire" && key != "POST /tasks/t_1/repin" {
			t.Errorf("an operator tool sent %s", key)
		}
	}
}

func TestOperatorRefusedInsideAgentStep(t *testing.T) {
	t.Setenv("GOWORKER_AGENT_TOKEN_FILE", "/tmp/token")
	err := RunOperator(context.Background(), client.New("/nonexistent"), "", strings.NewReader(""), io.Discard)
	var exit exitError
	if err == nil || !errors.As(err, &exit) || exit.code != 2 || !strings.Contains(err.Error(), "not available inside agent steps") {
		t.Fatalf("err = %v", err)
	}
}

func TestOperatorTaskWait(t *testing.T) {
	f := newOperatorFixture(t)
	f.mu.Lock()
	f.inbox = `{"items":[{"kind":"approval","task_id":"t_run","status":"awaiting_approval","next_actions":["goworker approve t_run"]}]}`
	f.mu.Unlock()
	tests := []struct {
		name      string
		args      string
		status    string
		want      []string
		wantError string
	}{
		{name: "already terminal", args: `{"ids":["t_rej"]}`, status: "running",
			want: []string{`"timed_out":false`, `"id":"t_rej"`, `"status":"rejected"`}},
		{name: "attention on an approval", args: `{"ids":["t_run"],"until":"attention"}`, status: "awaiting_approval",
			want: []string{`"timed_out":false`, `"status":"awaiting_approval"`, `"next_actions":["goworker approve t_run"]`}},
		{name: "any ends on the first task", args: `{"ids":["t_live","t_rej"],"any":true}`, status: "running",
			want: []string{`"timed_out":false`, `"id":"t_live"`, `"status":"rejected"`}},
		{name: "timeout is a result", args: `{"ids":["t_live"],"timeout_seconds":1}`, status: "running",
			want: []string{`"timed_out":true`, `"id":"t_live"`, `"status":"running"`}},
		{name: "unknown task", args: `{"ids":["t_gone"]}`, status: "running", wantError: "nope"},
		{name: "no ids", args: `{}`, status: "running", wantError: "ids is required"},
		{name: "unknown condition", args: `{"ids":["t_rej"],"until":"never"}`, status: "running", wantError: "until must be"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f.mu.Lock()
			f.status = tt.status
			f.mu.Unlock()
			r := f.call(t, "task_wait", tt.args)
			if tt.wantError != "" {
				if !r.IsError || !strings.Contains(r.Text, tt.wantError) {
					t.Fatalf("task_wait = %+v, want an error with %q", r, tt.wantError)
				}
				return
			}
			if r.IsError {
				t.Fatalf("task_wait = %+v, want a result", r)
			}
			for _, part := range tt.want {
				if !strings.Contains(r.Text, part) {
					t.Fatalf("task_wait = %s, want it to contain %s", r.Text, part)
				}
			}
		})
	}
}

func TestOperatorInboxAndNext(t *testing.T) {
	f := newOperatorFixture(t)
	for _, name := range []string{"inbox", "next"} {
		want := map[string]string{"inbox": `{"items":[]}`, "next": "null"}[name]
		if r := f.call(t, name, `{}`); r.IsError || r.Text != want {
			t.Fatalf("empty %s = %+v, want %s", name, r, want)
		}
	}
	f.mu.Lock()
	f.inbox = `{"items":[{"kind":"approval","task_id":"t_1","next_actions":["goworker approve t_1"]},{"kind":"failure","task_id":"t_2","next_actions":[]}]}`
	f.mu.Unlock()
	if r := f.call(t, "inbox", `{}`); r.IsError || !strings.Contains(r.Text, `"t_2"`) {
		t.Fatalf("inbox = %+v", r)
	}
	if r := f.call(t, "next", `{}`); r.IsError || !strings.Contains(r.Text, `"t_1"`) || strings.Contains(r.Text, "t_2") {
		t.Fatalf("next = %+v", r)
	}
}

func TestOperatorRequestChangesByTask(t *testing.T) {
	f := newOperatorFixture(t)
	f.mu.Lock()
	f.approvals = `{"approvals":[{"id":"ap1","task_id":"t_1","hash":"H","state":"pending","expires_at":"2026-12-21T00:00:00Z"}]}`
	f.mu.Unlock()
	if r := f.call(t, "approval_request_changes", `{"task":"t_1","feedback":"fix it"}`); r.IsError {
		t.Fatalf("by task = %+v", r)
	}
	if body := f.bodies["POST /approvals/ap1"]; !strings.Contains(body, `"hash":"H"`) || !strings.Contains(body, `"request_changes"`) {
		t.Fatalf("decision body %s", body)
	}
	for name, args := range map[string]string{
		"no pending approval": `{"task":"t_9","feedback":"x"}`,
		"task and id":         `{"task":"t_1","id":"ap1","hash":"H","feedback":"x"}`,
		"neither":             `{"feedback":"x"}`,
		"blank feedback":      `{"task":"t_1","feedback":" "}`,
	} {
		if r := f.call(t, "approval_request_changes", args); !r.IsError {
			t.Errorf("%s accepted: %+v", name, r)
		}
	}
}

func TestOperatorTaskDiff(t *testing.T) {
	f := newOperatorFixture(t)
	type part struct {
		Step, Patch string
		Size        int
		NextOffset  int `json:"next_offset"`
	}
	read := func(args string) part {
		t.Helper()
		var got part
		if r := f.call(t, "task_diff", args); r.IsError || json.Unmarshal([]byte(r.Text), &got) != nil {
			t.Fatalf("task_diff %s = %+v", args, r)
		}
		return got
	}
	first := read(`{"id":"t_1"}`)
	if first.Step != "implement" || first.Size != len(fixturePatch) || first.NextOffset != len(first.Patch) || !strings.HasSuffix(first.Patch, "+line\n") {
		t.Errorf("first part: step %q, size %d, next %d, %d bytes", first.Step, first.Size, first.NextOffset, len(first.Patch))
	}
	rest := read(fmt.Sprintf(`{"id":"t_1","offset":%d}`, first.NextOffset))
	if first.Patch+rest.Patch != fixturePatch || rest.NextOffset != 0 {
		t.Errorf("the parts do not add up to the patch: %d and %d bytes, next %d", len(first.Patch), len(rest.Patch), rest.NextOffset)
	}
	if past := read(`{"id":"t_1","offset":99999999}`); past.Patch != "" || past.NextOffset != 0 {
		t.Errorf("past the end = %+v", past)
	}
	for _, args := range []string{`{}`, `{"id":"t_1","offset":-1}`, `{"id":"t_404"}`} {
		if r := f.call(t, "task_diff", args); !r.IsError {
			t.Errorf("task_diff %s = %+v, want an error", args, r)
		}
	}
}

func TestOperatorApprovalShowByTask(t *testing.T) {
	f := newOperatorFixture(t)
	if r := f.call(t, "approval_show", `{"id":"t_1"}`); !r.IsError || !strings.Contains(r.Text, "no pending approval") {
		t.Errorf("without an approval = %+v", r)
	}
	f.approvals = `{"approvals":[{"id":"ap1","task_id":"t_1","hash":"H","subject":{"evidence":[{"step":"s","report":"rep"}]},"state":"pending"}]}`
	if r := f.call(t, "approval_show", `{"id":"t_1"}`); r.IsError || !strings.Contains(r.Text, `"hash":"H"`) || !strings.Contains(r.Text, `"report":"rep"`) {
		t.Errorf("by task = %+v", r)
	}
}
