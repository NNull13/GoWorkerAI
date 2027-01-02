package github

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
)

func TestNewGitHub(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, repository, label string
		wantErr                 bool
	}{
		{"valid", "owner/repo", "goworker", false},
		{"dots and dashes", "my-org/my.repo_1", "good first issue", false},
		{"no owner", "repo", "x", true},
		{"extra segment", "a/b/c", "x", true},
		{"traversal", "../repo", "x", true},
		{"parent name", "a/..", "x", true},
		{"query", "a/b?x=1", "x", true},
		{"empty label", "a/b", "", true},
		{"control label", "a/b", "x\ny", true},
		{"long label", "a/b", strings.Repeat("x", 101), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := NewIssues(tt.repository, tt.label)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

// fakeAPI serves canned bodies by path prefix and records every request.
type fakeAPI struct {
	events      map[string]string
	permissions map[string]string
	calls       []string
	err         error
	// badPermission answers permission reads with invalid JSON.
	badPermission bool
}

func (f *fakeAPI) read(_ context.Context, path string) ([]byte, error) {
	f.calls = append(f.calls, path)
	if f.err != nil {
		return nil, f.err
	}
	if login, ok := strings.CutPrefix(path, "repos/owner/repo/collaborators/"); ok {
		if f.badPermission {
			return []byte("{"), nil
		}
		perm, found := f.permissions[strings.TrimSuffix(login, "/permission")]
		if !found {
			return nil, ErrNotFound
		}
		return []byte(`{"permission":"` + perm + `"}`), nil
	}
	if body, ok := f.events[path]; ok {
		return []byte(body), nil
	}
	return nil, fmt.Errorf("unexpected path %s", path)
}

func event(id int64, name, label, actor, state string, number int, created string) string {
	return fmt.Sprintf(`{"id":%d,"event":%q,"created_at":%q,"actor":{"login":%q},"label":{"name":%q},`+
		`"issue":{"number":%d,"state":%q,"title":"Title %d","body":"Body","html_url":"https://github.com/owner/repo/issues/%d","user":{"login":"reporter"}}}`,
		id, name, created, actor, label, number, state, number, number)
}

const eventsPath = "repos/owner/repo/issues/events?page=1&per_page=100"

func newTestGitHub(t *testing.T, api *fakeAPI) *Issues {
	t.Helper()
	g, err := NewIssues("owner/repo", "Goworker")
	if err != nil {
		t.Fatal(err)
	}
	return g.WithAPI(api.read)
}

func TestGitHubPoll(t *testing.T) {
	t.Parallel()
	const (
		old = "2026-01-01T09:00:00Z"
		cur = "2026-01-01T10:01:30Z"
	)
	perms := map[string]string{"writer": "write", "admin": "admin", "reader": "read"}
	tests := []struct {
		name       string
		cursor     string
		events     []string
		wantKey    string
		wantCursor string
	}{
		{"no events", "2026-01-01T10:00:00Z", nil, "", ""},
		{"collaborator labeled", "2026-01-01T10:00:00Z", []string{event(7, "labeled", "goworker", "writer", "open", 3, cur)}, "7", ""},
		{"admin labeled", "5", []string{event(7, "labeled", "GoWorker", "admin", "open", 3, cur)}, "7", ""},
		{"read permission", "5", []string{event(7, "labeled", "goworker", "reader", "open", 3, cur)}, "", "7"},
		{"not a collaborator", "5", []string{event(7, "labeled", "goworker", "stranger", "open", 3, cur)}, "", "7"},
		{"other label", "5", []string{event(7, "labeled", "bug", "writer", "open", 3, cur)}, "", "7"},
		{"unlabeled", "5", []string{event(7, "unlabeled", "goworker", "writer", "open", 3, cur)}, "", "7"},
		{"closed issue", "5", []string{event(7, "labeled", "goworker", "writer", "closed", 3, cur)}, "", "7"},
		{"before publication", "2026-01-01T10:00:00Z", []string{event(7, "labeled", "goworker", "writer", "open", 3, old)}, "", ""},
		{"legacy publication minute", "2026-01-01T10:00:00Z", []string{
			event(8, "labeled", "goworker", "writer", "open", 3, "2026-01-01T10:01:00Z"),
			event(7, "labeled", "goworker", "writer", "open", 3, "2026-01-01T10:00:40Z"),
		}, "8", ""},
		{"exact publication at minute boundary", "2026-01-01T10:00:00.000Z", []string{
			event(8, "labeled", "goworker", "writer", "open", 3, "2026-01-01T10:00:01Z"),
			event(7, "labeled", "goworker", "writer", "open", 3, "2026-01-01T10:00:00Z"),
		}, "8", ""},
		{"already handled", "7", []string{event(7, "labeled", "goworker", "writer", "open", 3, cur)}, "", ""},
		{"oldest eligible first", "5", []string{
			event(9, "labeled", "goworker", "writer", "open", 4, cur),
			event(8, "labeled", "goworker", "stranger", "open", 3, cur),
			event(7, "labeled", "goworker", "writer", "open", 2, cur),
		}, "7", ""},
		{"skips untrusted before trusted", "5", []string{
			event(8, "labeled", "goworker", "writer", "open", 4, cur),
			event(7, "labeled", "goworker", "stranger", "open", 3, cur),
		}, "8", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			api := &fakeAPI{permissions: perms, events: map[string]string{eventsPath: "[" + strings.Join(tt.events, ",") + "]"}}
			got, err := newTestGitHub(t, api).Poll(t.Context(), tt.cursor, time.Time{})
			if err != nil {
				t.Fatal(err)
			}
			if got.Item.Key != tt.wantKey || got.Cursor != tt.wantCursor {
				t.Fatalf("key %q cursor %q, want %q and %q", got.Item.Key, got.Cursor, tt.wantKey, tt.wantCursor)
			}
		})
	}
}

func TestGitHubPollItemFields(t *testing.T) {
	t.Parallel()
	api := &fakeAPI{
		permissions: map[string]string{"writer": "write"},
		events:      map[string]string{eventsPath: "[" + event(7, "labeled", "goworker", "writer", "open", 3, "2026-01-01T10:00:00Z") + "]"},
	}
	got, err := newTestGitHub(t, api).Poll(t.Context(), "0", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"repository": "owner/repo", "number": 3, "title": "Title 3", "body": "Body",
		"url": "https://github.com/owner/repo/issues/3", "author": "reporter", "actor": "writer",
	}
	for k, v := range want {
		if got.Item.Fields[k] != v {
			t.Errorf("field %s = %v, want %v", k, got.Item.Fields[k], v)
		}
	}
}

func TestGitHubPollSkipsPullRequests(t *testing.T) {
	t.Parallel()
	pr := strings.Replace(event(7, "labeled", "goworker", "writer", "open", 3, "2026-01-01T10:00:00Z"),
		`"issue":{`, `"issue":{"pull_request":{"url":"x"},`, 1)
	api := &fakeAPI{permissions: map[string]string{"writer": "write"}, events: map[string]string{eventsPath: "[" + pr + "]"}}
	got, err := newTestGitHub(t, api).Poll(t.Context(), "0", time.Time{})
	if err != nil || got.Item.Key != "" || got.Cursor != "7" {
		t.Fatalf("poll = %+v, %v, want a skipped pull request", got, err)
	}
}

func TestGitHubPollChecksEachActorOnce(t *testing.T) {
	t.Parallel()
	api := &fakeAPI{
		permissions: map[string]string{},
		events: map[string]string{eventsPath: "[" + event(9, "labeled", "goworker", "stranger", "open", 3, "2026-01-01T10:00:00Z") + "," +
			event(8, "labeled", "goworker", "stranger", "open", 2, "2026-01-01T10:00:00Z") + "]"},
	}
	if _, err := newTestGitHub(t, api).Poll(t.Context(), "0", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if len(api.calls) != 2 {
		t.Fatalf("calls = %v, want one events read and one permission read", api.calls)
	}
}

func TestGitHubPollErrors(t *testing.T) {
	t.Parallel()
	labeled := "[" + event(7, "labeled", "goworker", "writer", "open", 3, "2026-01-01T10:00:00Z") + "]"
	tests := []struct {
		name   string
		cursor string
		api    *fakeAPI
	}{
		{"bad cursor", "not-a-cursor", &fakeAPI{}},
		{"api error", "5", &fakeAPI{err: errors.New("gh api failed")}},
		{"invalid json", "5", &fakeAPI{events: map[string]string{eventsPath: "{"}}},
		{"invalid permission json", "5", &fakeAPI{events: map[string]string{eventsPath: labeled}, badPermission: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := newTestGitHub(t, tt.api).Poll(t.Context(), tt.cursor, time.Time{}); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestGitHubPollPagesBackToCursor(t *testing.T) {
	t.Parallel()
	var first []string
	for id := int64(300); id > 200; id-- {
		first = append(first, event(id, "assigned", "", "writer", "open", 1, "2026-01-01T10:00:00Z"))
	}
	api := &fakeAPI{
		permissions: map[string]string{"writer": "write"},
		events: map[string]string{
			eventsPath: "[" + strings.Join(first, ",") + "]",
			"repos/owner/repo/issues/events?page=2&per_page=100": "[" + event(200, "labeled", "goworker", "writer", "open", 5, "2026-01-01T10:00:00Z") + "," +
				event(150, "labeled", "goworker", "writer", "open", 4, "2026-01-01T10:00:00Z") + "]",
		},
	}
	got, err := newTestGitHub(t, api).Poll(t.Context(), "180", time.Time{})
	if err != nil || got.Item.Key != "200" {
		t.Fatalf("poll = %+v, %v, want event 200 from the second page", got, err)
	}
}

func TestGitHubResolve(t *testing.T) {
	t.Parallel()
	const path = "repos/owner/repo/issues/events/7"
	tests := []struct {
		name    string
		key     string
		body    string
		perms   map[string]string
		wantErr bool
	}{
		{"qualifies", "7", event(7, "labeled", "goworker", "writer", "open", 3, "2026-01-01T10:00:00Z"), map[string]string{"writer": "write"}, false},
		{"issue closed meanwhile", "7", event(7, "labeled", "goworker", "writer", "closed", 3, "2026-01-01T10:00:00Z"), map[string]string{"writer": "write"}, true},
		{"actor lost access", "7", event(7, "labeled", "goworker", "writer", "open", 3, "2026-01-01T10:00:00Z"), map[string]string{"writer": "read"}, true},
		{"different event", "7", event(8, "labeled", "goworker", "writer", "open", 3, "2026-01-01T10:00:00Z"), map[string]string{"writer": "write"}, true},
		{"not an ID", "x", "", nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			api := &fakeAPI{permissions: tt.perms, events: map[string]string{path: tt.body}}
			item, err := newTestGitHub(t, api).Resolve(t.Context(), tt.key, "")
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil && item.Key != "7" {
				t.Fatalf("key = %q", item.Key)
			}
		})
	}
}

func TestGitHubSourceKey(t *testing.T) {
	t.Parallel()
	g, _ := NewIssues("owner/repo", "ready")
	if got := g.SourceKey(); got != "github/owner/repo/ready" {
		t.Fatalf("key = %q", got)
	}
}

func TestGitHubPollStopsAtPublicationTime(t *testing.T) {
	t.Parallel()
	var old []string
	for id := int64(300); id > 200; id-- {
		old = append(old, event(id, "labeled", "goworker", "writer", "open", 1, "2026-01-01T10:00:00Z"))
	}
	api := &fakeAPI{
		permissions: map[string]string{"writer": "write"},
		events:      map[string]string{eventsPath: "[" + strings.Join(old, ",") + "]"},
	}
	got, err := newTestGitHub(t, api).Poll(t.Context(), "2026-06-01T00:00:00Z", time.Time{})
	if err != nil || got.Item.Key != "" || got.Cursor != "" {
		t.Fatalf("poll = %+v, %v, want nothing new", got, err)
	}
	if len(api.calls) != 1 {
		t.Fatalf("poll read %d paths, want only the first page: %v", len(api.calls), api.calls)
	}
}

func TestGitHubRecentSaysWhatEachLabelDoes(t *testing.T) {
	t.Parallel()
	const at = "2026-01-01T10:01:30Z"
	pull := strings.Replace(event(5, "labeled", "goworker", "writer", "open", 9, at), `"state"`, `"pull_request":{},"state"`, 1)
	var many []string
	for id := int64(30); id > 30-triggers.MaxRecent-3; id-- {
		many = append(many, event(id, "labeled", "goworker", "writer", "open", int(id), at))
	}
	for _, tt := range []struct {
		name   string
		events []string
		want   []string
	}{
		{"reasons", []string{
			event(9, "labeled", "GoWorker", "writer", "open", 1, at), event(8, "labeled", "goworker", "reader", "open", 2, at),
			event(7, "labeled", "goworker", "writer", "closed", 3, at), event(6, "labeled", "bug", "writer", "open", 4, at), pull,
			event(4, "unlabeled", "goworker", "writer", "open", 1, at),
		}, []string{"9 Title 1 ", "8 Title 2 not_collaborator", "7 Title 3 issue_closed", "5 Title 9 pull_request"}},
		{"none", nil, nil},
		{"the last ones", many, []string{"30 Title 30 ", "29 Title 29 ", "28 Title 28 ", "27 Title 27 ", "26 Title 26 ", "25 Title 25 ",
			"24 Title 24 ", "23 Title 23 ", "22 Title 22 ", "21 Title 21 "}},
	} {
		api := &fakeAPI{events: map[string]string{eventsPath: "[" + strings.Join(tt.events, ",") + "]"}, permissions: map[string]string{"writer": "write", "reader": "read"}}
		items, err := newTestGitHub(t, api).Recent(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, item := range items {
			if item.At.IsZero() || item.By == "" {
				t.Errorf("%s: item without date or author: %+v", tt.name, item)
			}
			got = append(got, item.Key+" "+item.Title+" "+item.Refused)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
	if _, err := newTestGitHub(t, &fakeAPI{err: errors.New("no network")}).Recent(t.Context()); err == nil {
		t.Error("a failed read gave no error")
	}
}
