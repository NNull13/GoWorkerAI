package cli

import (
	"encoding/json"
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

// fakeTriggerDaemon serves the trigger routes on a Unix socket and records
// the requests it receives.
type fakeTriggerDaemon struct {
	mu       sync.Mutex
	paused   map[string]bool
	requests []string
	fired    []client.FireTriggerRequest
	started  []string
}

func startTriggerDaemon(t *testing.T) (*fakeTriggerDaemon, *client.Client) {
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
	d := &fakeTriggerDaemon{paused: map[string]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /triggers", func(w http.ResponseWriter, _ *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.requests = append(d.requests, "list")
		_ = json.NewEncoder(w).Encode(client.TriggerList{Triggers: []client.Trigger{
			{ID: "nightly", Source: "schedule", Paused: d.paused["nightly"], Events: []client.Event{{Seq: 3, Kind: "trigger_admitted"}}},
			{ID: "manual", Source: "fire", Events: []client.Event{{Seq: 5, Kind: "trigger_fired"}, {Seq: 1, Kind: "trigger_paused"}}},
		}})
	})
	mux.HandleFunc("POST /triggers/{id}/{action}", func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		id, action := r.PathValue("id"), r.PathValue("action")
		d.requests = append(d.requests, action+" "+id)
		switch action {
		case "pause", "resume":
			d.paused[id] = action == "pause"
			_ = json.NewEncoder(w).Encode(client.Acceptance{Accepted: true})
		case "fire":
			var req client.FireTriggerRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "bad", http.StatusBadRequest)
				return
			}
			d.fired = append(d.fired, req)
			_ = json.NewEncoder(w).Encode(client.Task{ID: "t_0001", Source: "trigger/" + id})
		case "start":
			var req client.StartTriggerRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "bad", http.StatusBadRequest)
				return
			}
			d.started = append(d.started, id+" "+req.Item)
			_ = json.NewEncoder(w).Encode(client.Task{ID: "t_0002", Source: "trigger/" + id})
		default:
			http.NotFound(w, r)
		}
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() { _ = srv.Close() })
	return d, client.New(socket)
}

func runJSON[T any](t *testing.T, c *client.Client, args ...string) T {
	t.Helper()
	var value T
	out := captureStdout(t, func() {
		if err := Run(t.Context(), Deps{}, c, args, ""); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	})
	if err := json.Unmarshal([]byte(out), &value); err != nil {
		t.Fatalf("%v output %q: %v", args, out, err)
	}
	return value
}

func TestTriggersCommandListPauseResumeFire(t *testing.T) {
	d, c := startTriggerDaemon(t)
	if list := runJSON[client.TriggerList](t, c, "triggers", "list").Triggers; len(list) != 2 || list[0].ID != "nightly" || list[0].Paused {
		t.Fatalf("list = %+v", list)
	}
	if got := runJSON[client.Acceptance](t, c, "triggers", "pause", "nightly"); !got.Accepted {
		t.Fatalf("pause = %+v", got)
	}
	if list := runJSON[client.TriggerList](t, c, "triggers", "list").Triggers; !list[0].Paused {
		t.Fatalf("list after pause = %+v", list)
	}
	if got := runJSON[client.Acceptance](t, c, "triggers", "resume", "nightly"); !got.Accepted {
		t.Fatalf("resume = %+v", got)
	}

	input := filepath.Join(t.TempDir(), "event.json")
	if err := os.WriteFile(input, []byte(`{"title":"hello"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if task := runJSON[client.Task](t, c, "triggers", "fire", "manual", "--request-id", "r1", "--input", input); task.Source != "trigger/manual" {
		t.Fatalf("fire = %+v", task)
	}
	runJSON[client.Task](t, c, "triggers", "run", "manual", "--request-id", "r2")
	if len(d.fired) != 2 || d.fired[0].RequestID != "r1" || string(d.fired[0].Data) != `{"title":"hello"}` ||
		d.fired[1].RequestID != "r2" || d.fired[1].Data != nil {
		t.Fatalf("fired = %+v", d.fired)
	}

	runJSON[client.Task](t, c, "triggers", "start", "nightly")
	runJSON[client.Task](t, c, "triggers", "start", "inbox", "7-1")
	if want := []string{"nightly ", "inbox 7-1"}; !slices.Equal(d.started, want) {
		t.Fatalf("started = %q, want %q", d.started, want)
	}

	if events := runJSON[client.EventList](t, c, "triggers", "log").Events; len(events) != 3 || events[0].Seq != 5 || events[2].Seq != 1 {
		t.Fatalf("log = %+v, want all events newest first", events)
	}
	if events := runJSON[client.EventList](t, c, "triggers", "log", "nightly").Events; len(events) != 1 || events[0].Seq != 3 {
		t.Fatalf("log nightly = %+v", events)
	}
	if err := Run(t.Context(), Deps{}, c, []string{"triggers", "log", "missing"}, ""); ExitStatus(err) == 0 {
		t.Fatal("log of a missing trigger succeeded")
	}
	want := []string{"list", "pause nightly", "list", "resume nightly", "fire manual", "fire manual", "start nightly", "start inbox", "list", "list", "list"}
	if !slices.Equal(d.requests, want) {
		t.Fatalf("requests = %v, want %v", d.requests, want)
	}
}

func TestTriggersCommandUsage(t *testing.T) {
	for _, args := range [][]string{
		{"list", "extra"}, {"pause"}, {"resume", "a", "b"}, {"fire", "manual"},
		{"fire", "manual", "--request-id"}, {"run", "manual", "--request-id", "r1", "extra"}, {"bogus"},
		{"fire", "manual", "--request-id", "r1", "--input", filepath.Join(t.TempDir(), "missing.json")},
	} {
		out := captureStdout(t, func() {
			if err := triggersCommand(t.Context(), nil, args); ExitStatus(err) != 2 {
				t.Errorf("triggers %q = %v, want usage error", args, err)
			}
		})
		if out != "" {
			t.Errorf("triggers %q printed %q", args, out)
		}
	}
}

const (
	eventFired  = `{"seq":5,"task_id":null,"kind":"trigger_fired","step":0,"data":{"id":"manual"},"at":"2026-12-01T10:00:00Z"}`
	eventPaused = `{"seq":1,"task_id":null,"kind":"trigger_paused","step":0,"data":{"id":"nightly"},"at":"2026-12-01T09:00:00Z"}`
	eventAdmit  = `{"seq":3,"task_id":"t_0001","kind":"trigger_admitted","step":0,"data":null,"at":"2026-12-01T09:30:00Z"}`
	triggerList = `{"triggers":[{"id":"nightly","source":"schedule","project":"","workflow":"","paused":false,"failures":0,"events":[` + eventPaused + `,` + eventAdmit + `]},` +
		`{"id":"manual","source":"fire","project":"","workflow":"","paused":false,"failures":0,"events":[` + eventFired + `]}]}`
)

func TestTriggersCommandWire(t *testing.T) {
	const task = `{"id":"t_0001","source":"trigger/manual"}`
	wantTask, marshalErr := json.Marshal(client.Task{ID: "t_0001", Source: "trigger/manual"})
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	tests := []struct {
		name    string
		args    []string
		routes  map[string]canned
		wantReq []recorded
		wantOut string
	}{
		{"list", []string{"triggers", "list"}, map[string]canned{"GET /triggers": {body: `{"triggers":[]}`}},
			[]recorded{{Method: "GET", URI: "/triggers"}}, "{\"triggers\":[]}\n"},
		{"list by default", []string{"triggers"}, map[string]canned{"GET /triggers": {body: `{"triggers":[]}`}},
			[]recorded{{Method: "GET", URI: "/triggers"}}, "{\"triggers\":[]}\n"},
		{"pause", []string{"triggers", "pause", "nightly"}, map[string]canned{"POST /triggers/nightly/pause": {body: `{"accepted":true}`}},
			[]recorded{{Method: "POST", URI: "/triggers/nightly/pause"}}, "{\"accepted\":true}\n"},
		{"resume", []string{"triggers", "resume", "nightly"}, map[string]canned{"POST /triggers/nightly/resume": {body: `{"accepted":true}`}},
			[]recorded{{Method: "POST", URI: "/triggers/nightly/resume"}}, "{\"accepted\":true}\n"},
		{"fire without input", []string{"triggers", "fire", "manual", "--request-id", "r1"}, map[string]canned{"POST /triggers/manual/fire": {body: task}},
			[]recorded{{Method: "POST", URI: "/triggers/manual/fire", Body: `{"request_id":"r1"}`}}, string(wantTask) + "\n"},
		{"new key", []string{"triggers", "key", "orders"}, map[string]canned{"POST /triggers/orders/key": {body: `{"key":"whsec_x"}`}},
			[]recorded{{Method: "POST", URI: "/triggers/orders/key"}}, "{\"key\":\"whsec_x\"}\n"},
		{"webhooks", []string{"triggers", "webhooks"}, map[string]canned{"GET /webhooks": {body: `{"listening":false,"addresses":[],"triggers":[]}`}},
			[]recorded{{Method: "GET", URI: "/webhooks"}}, "{\"listening\":false,\"addresses\":[],\"triggers\":[]}\n"},
		{"log of all triggers, newest first", []string{"triggers", "log"}, map[string]canned{"GET /triggers": {body: triggerList}},
			[]recorded{{Method: "GET", URI: "/triggers"}}, `{"events":[` + eventFired + `,` + eventAdmit + `,` + eventPaused + "]}\n"},
		{"log of one trigger", []string{"triggers", "log", "nightly"}, map[string]canned{"GET /triggers": {body: triggerList}},
			[]recorded{{Method: "GET", URI: "/triggers"}}, `{"events":[` + eventAdmit + `,` + eventPaused + "]}\n"},
		{"log without any trigger", []string{"triggers", "log"}, map[string]canned{"GET /triggers": {body: `{"triggers":[]}`}},
			[]recorded{{Method: "GET", URI: "/triggers"}}, "{\"events\":[]}\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, seen := startRecordingDaemon(t, tt.routes)
			var err error
			out := captureStdout(t, func() { err = Run(t.Context(), Deps{}, c, tt.args, "") })
			if err != nil {
				t.Fatal(err)
			}
			if got := seen(); !slices.Equal(got, tt.wantReq) {
				t.Errorf("requests = %+v, want %+v", got, tt.wantReq)
			}
			if out != tt.wantOut {
				t.Errorf("stdout = %q, want %q", out, tt.wantOut)
			}
		})
	}
}

func TestTriggersCommandSendsTheInputFile(t *testing.T) {
	input := filepath.Join(t.TempDir(), "event.json")
	if err := os.WriteFile(input, []byte(`{"title":"hello"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"fire", "run"} {
		t.Run(verb, func(t *testing.T) {
			c, seen := startRecordingDaemon(t, map[string]canned{"POST /triggers/manual/fire": {body: `{"id":"t_0001"}`}})
			var err error
			captureStdout(t, func() {
				err = Run(t.Context(), Deps{}, c, []string{"triggers", verb, "manual", "--input", input, "--request-id", "r7"}, "")
			})
			want := []recorded{{Method: "POST", URI: "/triggers/manual/fire", Body: `{"request_id":"r7","data":{"title":"hello"}}`}}
			if err != nil || !slices.Equal(seen(), want) {
				t.Errorf("err = %v, requests = %+v, want %+v", err, seen(), want)
			}
		})
	}
}

func TestTriggersCommandDaemonError(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		route    string
		answer   canned
		wantExit int
		wantText string
	}{
		{"pause unknown", []string{"triggers", "pause", "gone"}, "POST /triggers/gone/pause", errorAnswer(http.StatusNotFound, "NOT_FOUND", "trigger not found"), 3, "NOT_FOUND: trigger not found"},
		{"fire a paused trigger", []string{"triggers", "fire", "manual", "--request-id", "r1"}, "POST /triggers/manual/fire",
			errorAnswer(http.StatusConflict, "TRIGGER_PAUSED", "trigger is paused"), 4, "TRIGGER_PAUSED: trigger is paused"},
		{"list refused", []string{"triggers", "list"}, "GET /triggers", errorAnswer(http.StatusForbidden, "SCOPE_DENIED", "not allowed"), 6, "SCOPE_DENIED: not allowed"},
		{"log of a missing trigger", []string{"triggers", "log", "gone"}, "GET /triggers", canned{body: triggerList}, 3, "NOT_FOUND: trigger not found"},
		{"log when the daemon refuses", []string{"triggers", "log"}, "GET /triggers", errorAnswer(http.StatusConflict, "BUSY", "busy"), 4, "BUSY: busy"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := startRecordingDaemon(t, map[string]canned{tt.route: tt.answer})
			var err error
			out := captureStdout(t, func() { err = Run(t.Context(), Deps{}, c, tt.args, "") })
			if err == nil || ExitStatus(err) != tt.wantExit || err.Error() != tt.wantText {
				t.Errorf("error = %v (exit %d), want %q with exit %d", err, ExitStatus(err), tt.wantText, tt.wantExit)
			}
			if out != "" {
				t.Errorf("stdout = %q on an error", out)
			}
		})
	}
}

func TestTriggersCommandUsageLine(t *testing.T) {
	const wantLine = "usage: goworker triggers list | log [ID] | try ID | start ID [ITEM] | pause ID | resume ID | password ID | key ID | webhooks | run|fire ID --request-id ID [--input FILE|-]"
	for _, args := range [][]string{
		{"triggers", "list", "extra"}, {"triggers", "pause"}, {"triggers", "log", "a", "b"},
		{"triggers", "fire", "manual"}, {"triggers", "fire", "manual", "--request-id", "r1", "extra"}, {"triggers", "key"}, {"triggers", "webhooks", "extra"}, {"triggers", "bogus"},
	} {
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

func TestTriggerPasswordComesFromStdin(t *testing.T) {
	received := make(chan string, 1)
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
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req client.TriggerPasswordRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		received <- r.URL.Path + " " + req.Password
		_ = json.NewEncoder(w).Encode(client.Acceptance{Accepted: true})
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	prior := promptIn
	t.Cleanup(func() { promptIn = prior })
	tty := promptIsTTY
	promptIsTTY = func() bool { return false }
	t.Cleanup(func() { promptIsTTY = tty })
	promptIn = strings.NewReader("abcd efgh\nrest\n")
	if err := triggersCommand(t.Context(), client.New(socket), []string{"password", "inbox"}); err != nil {
		t.Fatal(err)
	}
	if got := <-received; got != "/triggers/inbox/password abcd efgh" {
		t.Fatalf("request = %q", got)
	}
	promptIn = strings.NewReader("\n")
	if err := triggersCommand(t.Context(), client.New(socket), []string{"password", "inbox"}); err == nil {
		t.Fatal("an empty password was sent")
	}
}
