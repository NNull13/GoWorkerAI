package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// waitState is one state a fake task goes through. The first is where it
// starts; each long poll of its feed moves it to the next.
type waitState struct {
	status   TaskStatus
	reason   string
	resumeAt bool
}

type waitTask struct {
	parent string
	states []waitState
	at     int
	events int64
}

// waitDaemon serves the routes WaitTasks uses. A long poll with nothing new
// moves the task to its next state and answers at once; with no state left it
// waits until the caller gives up, as the daemon does.
type waitDaemon struct {
	mu    sync.Mutex
	tasks map[string]*waitTask
	// pollErr is returned by every long poll, as a daemon that went away would.
	pollErr error
}

func newWaitDaemon(states map[string][]waitState) *waitDaemon {
	d := &waitDaemon{tasks: map[string]*waitTask{}}
	for name, list := range states {
		id, parent, _ := strings.Cut(name, " of ")
		d.tasks[id] = &waitTask{parent: parent, states: list, events: 1}
	}
	return d
}

func (d *waitDaemon) inbox() Inbox {
	items := []InboxItem{}
	for id, task := range d.tasks {
		state := task.states[task.at]
		item := InboxItem{TaskID: id, Status: state.status, Reason: state.reason}
		switch state.status {
		case TaskAwaitingApproval:
			item.Kind, item.NextActions = InboxApproval, []string{"goworker approve " + id}
		case TaskPaused:
			item.Kind, item.NextActions = InboxPaused, []string{"goworker resume"}
			if state.reason == PauseAnswerNeeded {
				item.AnswerNeeded = &AgentQuestion{Number: 1, Step: "write", Text: "Which order?"}
				item.NextActions = []string{"goworker answer " + id}
			}
			if state.resumeAt {
				at := time.Now().Add(time.Hour)
				item.ResumeAt = &at
			}
		case TaskFailed:
			item.Kind, item.NextActions = InboxFailure, []string{"goworker resubmit " + id}
		default:
			continue
		}
		items = append(items, item)
	}
	return Inbox{Items: items}
}

func (d *waitDaemon) RoundTrip(r *http.Request) (*http.Response, error) {
	d.mu.Lock()
	body, status, err := d.serve(r)
	d.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if status == 0 {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
}

// serve answers a request under the lock. Status 0 means "hold the request".
func (d *waitDaemon) serve(r *http.Request) (body any, status int, err error) {
	if r.URL.Path == "/inbox" {
		return d.inbox(), http.StatusOK, nil
	}
	id := r.URL.Query().Get("task")
	if r.URL.Path == "/events" && id == "" {
		return d.serveAll(r)
	}
	if r.URL.Path != "/events" {
		id = strings.TrimPrefix(r.URL.Path, "/tasks/")
	}
	task, ok := d.tasks[id]
	if !ok {
		return ErrorResponse{Code: "NOT_FOUND", Message: "no such task"}, http.StatusNotFound, nil
	}
	state := task.states[task.at]
	if r.URL.Path != "/events" {
		return Task{ID: id, ParentID: task.parent, Status: state.status, Reason: state.reason}, http.StatusOK, nil
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	wait := r.URL.Query().Has("wait")
	if wait && d.pollErr != nil {
		return nil, 0, &url.Error{Op: "Get", URL: r.URL.String(), Err: d.pollErr}
	}
	if wait && after >= task.events {
		if task.at+1 >= len(task.states) {
			return nil, 0, nil
		}
		task.at++
		task.events++
	}
	page := EventsPage{Events: []Event{}, Next: task.events}
	for seq := after + 1; seq <= task.events; seq++ {
		page.Events = append(page.Events, Event{Seq: seq})
	}
	return page, http.StatusOK, nil
}

// serveAll answers a long poll of the feed of every task: each one moves the
// first task, by name, that has a state left.
func (d *waitDaemon) serveAll(r *http.Request) (body any, status int, err error) {
	for _, id := range slices.Sorted(maps.Keys(d.tasks)) {
		task := d.tasks[id]
		if task.at+1 >= len(task.states) {
			continue
		}
		task.at++
		task.events++
		after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		kind := string(task.states[task.at].status)
		return EventsPage{Events: []Event{{Seq: after + 1, TaskID: &id, Kind: kind}}, Next: after + 1}, http.StatusOK, nil
	}
	return nil, 0, nil
}

func (d *waitDaemon) client() *Client {
	return &Client{http: &http.Client{Transport: d, Timeout: time.Minute}}
}

func TestWaitTasks(t *testing.T) {
	t.Parallel()
	running := waitState{status: TaskRunning}
	succeeded := waitState{status: TaskSucceeded}
	tests := []struct {
		name         string
		states       map[string][]waitState
		ids          []string
		opts         WaitOptions
		want         []TaskWait
		wantTimedOut bool
	}{
		{
			name:   "already terminal",
			states: map[string][]waitState{"a": {{status: TaskFailed, reason: "check failed"}}},
			ids:    []string{"a"},
			want:   []TaskWait{{ID: "a", Status: TaskFailed, Reason: "check failed", NextActions: []string{"goworker resubmit a"}}},
		},
		{
			name:   "becomes terminal",
			states: map[string][]waitState{"a": {running, running, succeeded}},
			ids:    []string{"a"},
			want:   []TaskWait{{ID: "a", Status: TaskSucceeded}},
		},
		{
			name:   "an approval is not terminal",
			states: map[string][]waitState{"a": {{status: TaskAwaitingApproval}, succeeded}},
			ids:    []string{"a"},
			want:   []TaskWait{{ID: "a", Status: TaskSucceeded}},
		},
		{
			name:   "attention on an approval",
			states: map[string][]waitState{"a": {running, {status: TaskAwaitingApproval}}},
			ids:    []string{"a"},
			opts:   WaitOptions{Until: WaitAttention},
			want:   []TaskWait{{ID: "a", Status: TaskAwaitingApproval, NextActions: []string{"goworker approve a"}}},
		},
		{
			name:   "attention on a paused login",
			states: map[string][]waitState{"a": {running, {status: TaskPaused, reason: PauseLoginRequired}}},
			ids:    []string{"a"},
			opts:   WaitOptions{Until: WaitAttention},
			want:   []TaskWait{{ID: "a", Status: TaskPaused, Reason: PauseLoginRequired, NextActions: []string{"goworker resume"}}},
		},
		{
			name:   "a quota pause is not attention",
			states: map[string][]waitState{"a": {running, {status: TaskPaused, reason: PauseProviderLimit, resumeAt: true}, succeeded}},
			ids:    []string{"a"},
			opts:   WaitOptions{Until: WaitAttention},
			want:   []TaskWait{{ID: "a", Status: TaskSucceeded}},
		},
		{
			name: "attention on a task that a waiting one launched",
			states: map[string][]waitState{
				"a": {running, {status: TaskWaiting}}, "b of a": {running, running}, "c of b": {running, {status: TaskAwaitingApproval}},
				"other": {{status: TaskAwaitingApproval}},
			},
			ids:  []string{"a"},
			opts: WaitOptions{Until: WaitAttention},
			want: []TaskWait{{ID: "a", Status: TaskWaiting, Reason: "task c needs a person", NextActions: []string{"goworker approve c"}}},
		},
		{
			name:   "attention already there on a launched task",
			states: map[string][]waitState{"a": {{status: TaskWaiting}}, "b of a": {{status: TaskAwaitingApproval}}},
			ids:    []string{"a"},
			opts:   WaitOptions{Until: WaitAttention},
			want:   []TaskWait{{ID: "a", Status: TaskWaiting, Reason: "task b needs a person", NextActions: []string{"goworker approve b"}}},
		},
		{
			name:   "a waiting task goes on alone",
			states: map[string][]waitState{"a": {{status: TaskWaiting}, running, succeeded}, "b of a": {succeeded}},
			ids:    []string{"a"},
			opts:   WaitOptions{Until: WaitAttention},
			want:   []TaskWait{{ID: "a", Status: TaskSucceeded}},
		},
		{
			name:   "all waits for every task",
			states: map[string][]waitState{"a": {succeeded}, "b": {running, running, succeeded}},
			ids:    []string{"a", "b"},
			want:   []TaskWait{{ID: "a", Status: TaskSucceeded}, {ID: "b", Status: TaskSucceeded}},
		},
		{
			name:   "any ends on the first task",
			states: map[string][]waitState{"a": {succeeded}, "b": {running}},
			ids:    []string{"a", "b"},
			opts:   WaitOptions{Any: true},
			want:   []TaskWait{{ID: "a", Status: TaskSucceeded}, {ID: "b", Status: TaskRunning}},
		},
		{
			name:         "timeout returns the last state",
			states:       map[string][]waitState{"a": {running}},
			ids:          []string{"a"},
			opts:         WaitOptions{Timeout: 20 * time.Millisecond},
			want:         []TaskWait{{ID: "a", Status: TaskRunning}},
			wantTimedOut: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, timedOut, err := newWaitDaemon(tt.states).client().WaitTasks(t.Context(), tt.ids, tt.opts)
			if err != nil || timedOut != tt.wantTimedOut {
				t.Fatalf("WaitTasks = timed out %t, %v; want timed out %t", timedOut, err, tt.wantTimedOut)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("WaitTasks = %+v, want %+v", got, tt.want)
			}
			for i, want := range tt.want {
				if got[i].ID != want.ID || got[i].Status != want.Status || got[i].Reason != want.Reason ||
					strings.Join(got[i].NextActions, "|") != strings.Join(want.NextActions, "|") {
					t.Errorf("task %d = %+v, want %+v", i, got[i], want)
				}
			}
		})
	}
}

func TestWaitTasksFailures(t *testing.T) {
	t.Parallel()
	gone := errors.New("connection refused")
	tests := []struct {
		name    string
		ids     []string
		pollErr error
		check   func(error) bool
	}{
		{name: "unknown task", ids: []string{"a", "missing"}, check: func(err error) bool {
			var api *APIError
			return errors.As(err, &api) && api.StatusCode == http.StatusNotFound
		}},
		{name: "empty id", ids: []string{""}, check: func(err error) bool { return errors.Is(err, ErrInvalidID) }},
		{name: "daemon went away", ids: []string{"a"}, pollErr: gone, check: func(err error) bool {
			var transport *TransportError
			return errors.As(err, &transport) && errors.Is(err, gone)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := newWaitDaemon(map[string][]waitState{"a": {{status: TaskRunning}}})
			d.pollErr = tt.pollErr
			if _, _, err := d.client().WaitTasks(t.Context(), tt.ids, WaitOptions{}); err == nil || !tt.check(err) {
				t.Fatalf("WaitTasks error = %v", err)
			}
		})
	}
}

func TestWaitTasksStopsWhenTheCallerGivesUp(t *testing.T) {
	t.Parallel()
	d := newWaitDaemon(map[string][]waitState{"a": {{status: TaskRunning}}})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, timedOut, err := d.client().WaitTasks(ctx, []string{"a"}, WaitOptions{}); !errors.Is(err, context.Canceled) || timedOut {
		t.Fatalf("WaitTasks = timed out %t, %v; want a canceled context", timedOut, err)
	}
}

func TestInboxItemNeedsPerson(t *testing.T) {
	t.Parallel()
	later := time.Now().Add(time.Hour)
	tests := []struct {
		name string
		item InboxItem
		want bool
	}{
		{"approval", InboxItem{Kind: InboxApproval}, true},
		{"paused for a login", InboxItem{Kind: InboxPaused, Reason: PauseLoginRequired}, true},
		{"paused until a quota renews", InboxItem{Kind: InboxPaused, Reason: PauseProviderLimit, ResumeAt: &later}, false},
		{"a spent budget", InboxItem{Kind: InboxBudget, ResumeAt: &later}, false},
		{"failure", InboxItem{Kind: InboxFailure}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.item.NeedsPerson(); got != tt.want {
				t.Fatalf("NeedsPerson = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestWaitTasksAnyFailsOnAMissingTask(t *testing.T) {
	t.Parallel()
	d := newWaitDaemon(map[string][]waitState{"a": {{status: TaskSucceeded}}})
	_, _, err := d.client().WaitTasks(t.Context(), []string{"a", "missing"}, WaitOptions{Any: true})
	var api *APIError
	if !errors.As(err, &api) || api.StatusCode != http.StatusNotFound {
		t.Fatalf("WaitTasks error = %v, want the missing task's 404 whatever the order of events", err)
	}
}

// The question reaches whoever waits, also when a task further down asks it.
func TestWaitTasksBringsTheQuestion(t *testing.T) {
	t.Parallel()
	asks := waitState{status: TaskPaused, reason: PauseAnswerNeeded}
	for _, tt := range []struct {
		name   string
		states map[string][]waitState
		want   string
	}{
		{"its own", map[string][]waitState{"a": {{status: TaskRunning}, asks}}, "a"},
		{"of one below", map[string][]waitState{"a": {{status: TaskWaiting}}, "b of a": {asks}}, "b"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			waits, timedOut, err := newWaitDaemon(tt.states).client().WaitTasks(t.Context(), []string{"a"}, WaitOptions{Until: WaitAttention})
			if err != nil || timedOut || waits[0].AnswerNeeded == nil || waits[0].AnswerNeeded.Text != "Which order?" || waits[0].AnswerTask != tt.want {
				t.Errorf("WaitTasks = %+v, %t, %v", waits, timedOut, err)
			}
		})
	}
}
