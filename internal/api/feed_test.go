package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

type observedFeedStore struct {
	*sqlite.Store
	empty chan struct{}
}

func (s observedFeedStore) EventsAfter(ctx context.Context, after int64, limit int, task string) ([]storage.FeedEvent, error) {
	events, err := s.Store.EventsAfter(ctx, after, limit, task)
	if err == nil && len(events) == 0 {
		select {
		case s.empty <- struct{}{}:
		default:
		}
	}
	return events, err
}

func TestEventsLongPollWakesAfterCommit(t *testing.T) {
	db := openFeedStore(t)
	store := observedFeedStore{Store: db, empty: make(chan struct{}, 1)}
	h := hub.New(hub.Deps{Store: store})
	handler := NewHandler(h, store, testOperatorToken)
	revision, err := db.Publish(t.Context(), "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.Submit(t.Context(), revision.ID, storage.Request{Workflow: "test", Project: "repo", Signature: testSignature})
	if err != nil {
		t.Fatal(err)
	}
	initial := getFeedJSON[client.EventsPage](t, handler, "/events")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	type completed struct {
		response *httptest.ResponseRecorder
		at       time.Time
	}
	done := make(chan completed, 1)
	go func() {
		response := httptest.NewRecorder()
		url := fmt.Sprintf("/events?after=%d&wait=5s&task=%s", initial.Next, task.ID)
		handler.ServeHTTP(response, operatorRequest(http.MethodGet, url, nil).WithContext(ctx))
		done <- completed{response, time.Now()}
	}()
	emptyRead := func() {
		t.Helper()
		select {
		case <-store.empty:
		case <-time.After(2 * time.Second):
			t.Fatal("long poll did not query the feed")
		}
	}
	emptyRead()
	if _, err := db.Publish(ctx, revision.ID, []byte(`{"changed":true}`), storage.DispatchLimits{MaxSlots: 1}); err != nil {
		t.Fatal(err)
	}
	emptyRead() // The publication wakes the query but does not match its task filter.
	start := time.Now()
	if err := h.Cancel(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-done:
		elapsed := result.at.Sub(start)
		t.Logf("commit and wake took %s (target under 100 ms)", elapsed)
		// Give loaded or race-instrumented CI extra time for SQLite and scheduling.
		if elapsed > 500*time.Millisecond {
			t.Fatalf("long poll took %s to wake", elapsed)
		}
		page := decodeFeedJSON[client.EventsPage](t, result.response)
		if len(page.Events) != 1 || page.Events[0].Kind != "cancelled" ||
			page.Events[0].TaskID == nil || *page.Events[0].TaskID != task.ID || page.Next != page.Events[0].Seq {
			t.Fatalf("long poll returned %+v", page)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("long poll did not return after the commit")
	}
}

func TestEventsQueryValidationAndTimeout(t *testing.T) {
	for _, query := range []string{
		"after=-1", "after=broken", "after=1&after=2",
		"wait=-5s", "wait=broken", "wait=1s&wait=2s",
		"limit=0", "limit=broken", "limit=1&limit=2",
		"task=%ZZ", "task=a&task=b", "task_id=t_0001", "unknown=1",
	} {
		handler := NewHandler(hub.New(hub.Deps{}), nil, testOperatorToken)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, operatorRequest(http.MethodGet, "/events?"+query, nil))
		if response.Code != http.StatusBadRequest {
			t.Errorf("query %q returned %d: %s", query, response.Code, response.Body.String())
		}
	}
	_, opts, err := eventQuery("wait=61s&limit=1001")
	if err != nil || opts.Wait != time.Minute || opts.Limit != 1000 {
		t.Fatalf("bounded options = %+v, %v", opts, err)
	}
	db := openFeedStore(t)
	handler := NewHandler(hub.New(hub.Deps{Store: db}), db, testOperatorToken)
	page := getFeedJSON[client.EventsPage](t, handler, "/events?after=7&wait=10ms")
	if page.Events == nil || len(page.Events) != 0 || page.Next != 7 {
		t.Fatalf("timeout page = %+v", page)
	}
	missing := httptest.NewRecorder()
	handler.ServeHTTP(missing, operatorRequest(http.MethodGet, "/events?task=missing", nil))
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing task response = %d: %s", missing.Code, missing.Body.String())
	}
}

func TestEventPageStopsAtResponseSizeAndPreservesCursor(t *testing.T) {
	payload := json.RawMessage(`{"reason":"` + strings.Repeat("x", 10000) + `"}`)
	events := make([]storage.FeedEvent, 1000)
	for i := range events {
		events[i].Seq = int64(i + 1)
		events[i].Data = payload
	}
	first, err := feedPage(0, events, len(events))
	if err != nil || len(first.Events) == 0 || len(first.Events) >= len(events) || first.Next != int64(len(first.Events)) || !first.More {
		t.Fatalf("first page has %d rows, cursor %d, error %v", len(first.Events), first.Next, err)
	}
	raw, err := json.Marshal(first)
	if err != nil || len(raw) > client.MaxResponseBytes {
		t.Fatalf("first page encoded to %d bytes, error %v", len(raw), err)
	}
	second, err := feedPage(first.Next, events[first.Next:], len(events))
	if err != nil || len(first.Events)+len(second.Events) != len(events) || second.Next != int64(len(events)) || second.More {
		t.Fatalf("second page has %d rows, cursor %d, error %v", len(second.Events), second.Next, err)
	}
}

func TestEventsSayWhetherMoreWait(t *testing.T) {
	db := openFeedStore(t)
	handler := NewHandler(hub.New(hub.Deps{Store: db}), db, testOperatorToken)
	expected := ""
	for i := range 3 {
		revision, err := db.Publish(t.Context(), expected, fmt.Appendf(nil, `{"n":%d}`, i), storage.DispatchLimits{MaxSlots: 1})
		if err != nil {
			t.Fatal(err)
		}
		expected = revision.ID
	}
	read := func(query string) client.EventsPage {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, operatorRequest(http.MethodGet, "/events?"+query, nil))
		return decodeFeedJSON[client.EventsPage](t, response)
	}
	all := read("")
	if len(all.Events) < 3 || all.More {
		t.Fatalf("whole feed has %d events, more %t", len(all.Events), all.More)
	}
	n := len(all.Events)
	for limit, more := range map[int]bool{1: true, n - 1: true, n: false} {
		if page := read(fmt.Sprintf("limit=%d", limit)); len(page.Events) != limit || page.More != more {
			t.Errorf("limit %d of %d = %d events, more %t, want more %t", limit, n, len(page.Events), page.More, more)
		}
	}
	if page := read(fmt.Sprintf("after=%d", all.Next)); len(page.Events) != 0 || page.More {
		t.Errorf("page after the end = %+v", page)
	}
}

func TestHubStatusJSONShape(t *testing.T) {
	db := openFeedStore(t)
	handler := NewHandler(hub.New(hub.Deps{Store: db}), db, testOperatorToken)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, operatorRequest(http.MethodGet, "/hub", nil))
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["active_tasks"]) != "[]" || string(raw["max_slots"]) != "1" || string(raw["full"]) != "[]" {
		t.Fatalf("idle hub JSON = %s", rec.Body.String())
	}
}

func TestHubStatusWaitsForAnAutomaticDecision(t *testing.T) {
	db := openFeedStore(t)
	h := hub.New(hub.Deps{Store: db})
	handler := NewHandler(h, db, testOperatorToken)
	h.Gates.RLock()
	answered := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, operatorRequest(http.MethodGet, "/hub", nil))
		answered <- rec.Code
	}()
	select {
	case code := <-answered:
		t.Errorf("GET /hub answered %d during an automatic decision", code)
		answered <- code
	case <-time.After(50 * time.Millisecond):
	}
	h.Gates.RUnlock()
	if code := <-answered; code != http.StatusOK {
		t.Fatalf("GET /hub = %d after the decision", code)
	}
}

func TestHubStatusAcrossInterruptionAndResume(t *testing.T) {
	db := openFeedStore(t)
	handler := NewHandler(hub.New(hub.Deps{Store: db}), db, testOperatorToken)
	empty := getFeedJSON[client.HubStatus](t, handler, "/hub")
	if empty.Paused || empty.Queued != 0 || empty.Revision != nil ||
		empty.ActiveTasks == nil || len(empty.ActiveTasks) != 0 || empty.MaxSlots != 1 {
		t.Fatalf("initial hub = %+v", empty)
	}
	ctx := t.Context()
	revision, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := db.Submit(ctx, revision.ID, storage.Request{Project: "repo", Workflow: "test", Signature: testSignature}); err != nil {
			t.Fatal(err)
		}
	}
	active, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertHub := func(paused bool, activeID string) {
		t.Helper()
		status := getFeedJSON[client.HubStatus](t, handler, "/hub")
		if status.Paused != paused || status.Queued != 1 || status.Revision == nil || *status.Revision != revision.ID ||
			status.MaxSlots != 1 || status.ActiveTasks == nil ||
			strings.Join(status.ActiveTasks, " ") != activeID {
			t.Fatalf("hub while paused=%v active=%q: %+v", paused, activeID, status)
		}
	}
	assertHub(false, active.ID)
	full := getFeedJSON[client.HubStatus](t, handler, "/hub").Full
	if len(full) != 1 || full[0].Project != "repo" || full[0].MaxParallel != 1 || full[0].Waiting != 1 || !slices.Equal(full[0].Tasks, []string{active.ID}) || full[0].AwaitingApproval == nil {
		t.Fatalf("full projects = %+v", full)
	}
	if got := getFeedJSON[client.HubStatus](t, handler, "/hub").ActiveTasks; !slices.Equal(got, []string{active.ID}) {
		t.Fatalf("active tasks = %v, want [%s]", got, active.ID)
	}
	if err := db.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	task, err := db.Get(ctx, active.ID)
	if err != nil || task.Status != tasks.Interrupted {
		t.Fatalf("recovered task = %+v, %v", task, err)
	}
	assertHub(true, "")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, operatorRequest(http.MethodPost, "/resume?force=true", nil))
	if result := decodeFeedJSON[client.ResumeResult](t, response); !result.Resumed {
		t.Fatal("resume was not accepted")
	}
	assertHub(false, "")
}

func openFeedStore(t *testing.T) *sqlite.Store {
	t.Helper()
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func getFeedJSON[T any](t *testing.T, handler http.Handler, url string) T {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, operatorRequest(http.MethodGet, url, nil).WithContext(t.Context()))
	return decodeFeedJSON[T](t, response)
}

func decodeFeedJSON[T any](t *testing.T, response *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if response.Code != http.StatusOK {
		t.Fatalf("response = %d: %s", response.Code, response.Body.String())
	}
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		t.Fatal(err)
	}
	return value
}
