//go:build unix

package fake

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/runtime"
)

func collect() (*[]runtime.AgentEvent, func(runtime.AgentEvent)) {
	var evs []runtime.AgentEvent
	return &evs, func(e runtime.AgentEvent) { evs = append(evs, e) }
}

func TestDeterministic(t *testing.T) {
	step := runtime.AgentStep{Prompt: "hello"}
	a, err := New(Config{}).Run(context.Background(), step, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(Config{}).Run(context.Background(), step, nil)
	if err != nil || a != b || a.ExitCode != 0 || !strings.HasPrefix(a.Output, "fake: ok") {
		t.Fatalf("got %+v and %+v, %v", a, b, err)
	}
	if !a.Usage.Known || a.Usage.TokensIn != 5 || a.Usage.Cost.Known {
		t.Fatalf("usage %+v", a.Usage)
	}
}

func TestEmitsEveryKind(t *testing.T) {
	evs, sink := collect()
	res, err := New(Config{Events: FullScript(), SessionID: "s1", ExitCode: 2}).Run(context.Background(), runtime.AgentStep{Prompt: "p"}, sink)
	if err != nil || res.SessionID != "s1" || res.ExitCode != 2 {
		t.Fatalf("%+v, %v", res, err)
	}
	seen := map[runtime.EventKind]bool{}
	for _, e := range *evs {
		seen[e.Kind] = true
	}
	for _, k := range runtime.AgentEventKinds() {
		if !seen[k] {
			t.Errorf("kind %q not emitted", k)
		}
	}
}

func TestConfiguredUsageAndMessage(t *testing.T) {
	u := runtime.Usage{}
	res, err := New(Config{Message: "m", Usage: &u}).Run(context.Background(), runtime.AgentStep{}, nil)
	if err != nil || res.Message != "m" || res.Output != "m" || res.Usage.Known {
		t.Fatalf("%+v, %v", res, err)
	}
}

func TestCancelTimeoutAndValidation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if res, err := New(Config{}).Run(ctx, runtime.AgentStep{}, nil); !errors.Is(err, context.Canceled) || res.ExitCode != -1 {
		t.Fatalf("canceled: %+v, %v", res, err)
	}
	_, err := New(Config{Hang: true}).Run(context.Background(), runtime.AgentStep{Timeout: 50 * time.Millisecond}, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("hang: %v", err)
	}
	if _, err := New(Config{}).Run(context.Background(), runtime.AgentStep{Timeout: -1}, nil); err == nil {
		t.Fatal("negative timeout accepted")
	}
}

func TestLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.log")
	step := runtime.AgentStep{LogPath: path}
	if _, err := New(Config{}).Run(context.Background(), step, nil); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "adapter: fake") || !strings.Contains(string(data), "status: exit status 0") {
		t.Fatalf("log: %q", data)
	}
	if _, err := New(Config{}).Run(context.Background(), step, nil); err == nil {
		t.Fatal("existing log path was reused")
	}
	hung := filepath.Join(t.TempDir(), "hang.log")
	New(Config{Hang: true}).Run(context.Background(), runtime.AgentStep{LogPath: hung, Timeout: 20 * time.Millisecond}, nil)
	if data, _ := os.ReadFile(hung); !strings.Contains(string(data), "status: stopped") {
		t.Fatalf("hang log: %q", data)
	}
}
