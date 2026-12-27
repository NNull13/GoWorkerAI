package hub_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	gitws "github.com/NNull13/GoWorkerAI/v2/internal/workspaces/git"
)

func TestDiskWarning(t *testing.T) {
	t.Parallel()
	const gib = 1 << 30
	for _, tt := range []struct {
		name          string
		free          uint64
		err           error
		warns, blocks bool
	}{
		{name: "plenty", free: 5 * gib},
		{name: "little", free: 3 * gib, warns: true},
		{name: "full", free: gib, warns: true, blocks: true},
		{name: "unreadable", err: errors.New("no answer")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := hub.New(hub.Deps{StateDir: t.TempDir(), FreeSpace: func(string) (uint64, error) { return tt.free, tt.err }})
			got := h.DiskWarning()
			if (got != nil) != tt.warns || got != nil && got.Blocked != tt.blocks {
				t.Errorf("DiskWarning() = %+v", got)
			}
		})
	}
}

// A full disk keeps a task queued, without failing it, until there is room.
func TestNoTaskStartsOnAFullDisk(t *testing.T) {
	ctx := t.Context()
	db := hubtest.OpenStore(t)
	config := fmt.Sprintf(`{"apiVersion":"goworker/v1","projects":{"repo":{"root":%q}},"profiles":{"agent":{"adapter":"fake"}},
		"workflows":{"demo":{"projects":["repo"],"steps":[{"id":"write","type":"agent","profile":"agent"}]}}}`, hubtest.ParallelRepo(t))
	rev, err := db.Publish(ctx, "none", []byte(config), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "repo", Signature: hubtest.Signature})
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	cached := filepath.Join(stateDir, "build-cache", "repo", "file")
	if err := os.MkdirAll(filepath.Dir(cached), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cached, []byte("compiled"), 0o600); err != nil {
		t.Fatal(err)
	}
	var room atomic.Bool
	var checks atomic.Int64
	h := hub.New(hub.Deps{
		StateDir: stateDir, Store: db, Specs: hubtest.Adapters(), Workspace: gitws.New(),
		NewAgent: func(string, agents.Options) (agents.Agent, error) { return fake.New(fake.Config{}), nil },
		FreeSpace: func(string) (uint64, error) {
			checks.Add(1)
			if room.Load() {
				return 10 << 30, nil
			}
			return 1 << 30, nil
		},
	})
	hubtest.StartHub(t, h)

	for deadline := time.Now().Add(hubtest.Wait); checks.Load() < 6; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the free space was not checked again")
		}
	}
	if got, err := db.Get(ctx, task.ID); err != nil || got.Status != tasks.Queued {
		t.Fatalf("task on a full disk = %+v, %v; want queued", got, err)
	}
	if _, err := os.Stat(cached); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the build cache was not emptied: %v", err)
	}
	if warning := h.DiskWarning(); warning == nil || !warning.Blocked || !strings.Contains(warning.Message, "1.0 GiB free") {
		t.Errorf("DiskWarning() = %+v", warning)
	}

	room.Store(true)
	hubtest.WaitForStatus(t, db, task.ID, tasks.Succeeded)
}
