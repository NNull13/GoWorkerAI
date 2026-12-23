package hub

import (
	"context"
	"errors"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestKeepAwakeNeededTracksActiveRevision(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	h := New(Deps{Store: db, Specs: testAdapters()})
	check := func(label string, want bool) {
		t.Helper()
		got, err := h.KeepAwakeNeeded(ctx)
		if err != nil || got != want {
			t.Fatalf("%s: KeepAwakeNeeded = %t, %v, want %t", label, got, err, want)
		}
	}

	check("no revision", false)
	config := `"apiVersion":"goworker/v1","projects":{"repo":{"root":"/repo"}},
		"profiles":{"fake":{"adapter":"fake"}},
		"workflows":{"demo":{"projects":["repo"],"steps":[{"id":"run","type":"agent","profile":"fake"}]}}`
	initial, err := h.Publish(ctx, []byte("{"+config+"}"), "none", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.Submit(ctx, storage.Request{Workflow: "demo", Project: "repo"}); err != nil {
		t.Fatal(err)
	}
	check("queued with setting omitted", true)

	disabled, err := h.Publish(ctx, []byte(`{"keep_awake":false,`+config+"}"), initial.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	check("queued with the setting disabled", false)
	if _, err := db.Claim(ctx); err != nil {
		t.Fatal(err)
	}
	check("slot held with the setting disabled", false)

	if _, err := h.Publish(ctx, []byte(`{"keep_awake":true,`+config+"}"), disabled.ID, false); err != nil {
		t.Fatal(err)
	}
	check("slot held after enabling", true)
}

func TestKeepAwakeNeededUsesSlotHoldersAndDispatchState(t *testing.T) {
	id := "r_0001"
	task := "t_0001"
	const data = `{"apiVersion":"goworker/v1","keep_awake":true,
		"projects":{"repo":{"root":"/repo"}},
		"profiles":{"fake":{"adapter":"fake"}},
		"workflows":{"demo":{"projects":["repo"],"steps":[{"id":"run","type":"agent","profile":"fake"}]}}}`
	for _, tc := range []struct {
		name   string
		status storage.HubStatus
		want   bool
	}{
		{name: "paused but slots held", status: storage.HubStatus{Paused: true, ActiveTasks: []string{task}, Revision: &id}, want: true},
		{name: "paused with queue only", status: storage.HubStatus{Paused: true, Queued: 1, Revision: &id}},
		{name: "waiting on approval", status: storage.HubStatus{ActiveTask: &task, Revision: &id}},
		{name: "waiting on quota", status: storage.HubStatus{Revision: &id}},
		{name: "waiting on intervention", status: storage.HubStatus{Paused: true, Revision: &id}},
		{name: "no revision even with queue", status: storage.HubStatus{Queued: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &keepAwakeStore{status: tc.status, revision: tasks.Revision{ID: id, Data: []byte(data)}}
			h := Hub{db: db, specs: testAdapters()}
			got, err := h.KeepAwakeNeeded(t.Context())
			if err != nil || got != tc.want {
				t.Fatalf("KeepAwakeNeeded = %t, %v, want %t", got, err, tc.want)
			}
		})
	}
}

func TestKeepAwakeNeededReturnsReadErrors(t *testing.T) {
	id := "r_0001"
	failed := errors.New("read failed")
	for _, tc := range []struct {
		name string
		db   *keepAwakeStore
	}{
		{name: "status", db: &keepAwakeStore{statusErr: failed}},
		{name: "revision", db: &keepAwakeStore{status: storage.HubStatus{Queued: 1, Revision: &id}, revisionErr: failed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := Hub{db: tc.db}
			if _, err := h.KeepAwakeNeeded(t.Context()); !errors.Is(err, failed) {
				t.Fatalf("error = %v, want %v", err, failed)
			}
		})
	}
}

type keepAwakeStore struct {
	storage.Store
	status      storage.HubStatus
	statusErr   error
	revision    tasks.Revision
	revisionErr error
}

func (s *keepAwakeStore) HubStatus(context.Context) (storage.HubStatus, error) {
	return s.status, s.statusErr
}

func (s *keepAwakeStore) Revision(_ context.Context, id string) (tasks.Revision, error) {
	if s.revisionErr != nil {
		return tasks.Revision{}, s.revisionErr
	}
	if id != s.revision.ID {
		return tasks.Revision{}, storage.ErrNotFound
	}
	return s.revision, nil
}
