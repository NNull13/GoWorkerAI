package cli

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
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

	if events := runJSON[client.EventList](t, c, "triggers", "log").Events; len(events) != 3 || events[0].Seq != 5 || events[2].Seq != 1 {
		t.Fatalf("log = %+v, want all events newest first", events)
	}
	if events := runJSON[client.EventList](t, c, "triggers", "log", "nightly").Events; len(events) != 1 || events[0].Seq != 3 {
		t.Fatalf("log nightly = %+v", events)
	}
	if err := Run(t.Context(), Deps{}, c, []string{"triggers", "log", "missing"}, ""); ExitStatus(err) == 0 {
		t.Fatal("log of a missing trigger succeeded")
	}
	want := []string{"list", "pause nightly", "list", "resume nightly", "fire manual", "fire manual", "list", "list", "list"}
	if !slices.Equal(d.requests, want) {
		t.Fatalf("requests = %v, want %v", d.requests, want)
	}
}

func TestTriggersCommandUsage(t *testing.T) {
	for _, args := range [][]string{
		{}, {"list", "extra"}, {"pause"}, {"resume", "a", "b"}, {"fire", "manual"},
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
