package github

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
)

const (
	pullsPath = "repos/owner/repo/pulls?base=develop&direction=desc&page=1&per_page=100&sort=updated&state=open"
	tenAM     = "2026-01-01T10:00:00Z"
)

func pull(number int, author, created, updated string, draft bool) string {
	return fmt.Sprintf(`{"number":%d,"state":"open","draft":%t,"title":"Title %d","body":"Body","html_url":"https://github.com/owner/repo/pull/%d",`+
		`"created_at":%q,"updated_at":%q,"user":{"login":%q},"head":{"ref":"feature","sha":"abc"},"base":{"ref":"develop"}}`,
		number, draft, number, number, created, updated, author)
}

func readyEvent(number int, at string) string {
	return fmt.Sprintf(`{"id":1,"event":"ready_for_review","created_at":%q,"issue":{"number":%d}}`, at, number)
}

func newTestPulls(t *testing.T, api API, drafts bool) *Pulls {
	t.Helper()
	p, err := NewPulls("owner/repo", "develop", drafts)
	if err != nil {
		t.Fatal(err)
	}
	return p.WithAPI(api)
}

func TestPullRequestsPoll(t *testing.T) {
	t.Parallel()
	const before, after, later = "2026-01-01T09:00:00Z", "2026-01-01T10:05:00Z", "2026-01-01T10:09:00Z"
	for _, tt := range []struct {
		name, cursor string
		drafts       bool
		pulls        []string
		events       []string
		wantKey      string
		wantCursor   string
	}{
		{name: "none", cursor: tenAM},
		{name: "opened", cursor: tenAM, pulls: []string{pull(7, "writer", after, after, false)}, wantKey: after + "/7"},
		{name: "opened before publication", cursor: tenAM, pulls: []string{pull(7, "writer", before, after, false)}, wantCursor: after},
		{name: "already handled", cursor: after + "/7", pulls: []string{pull(7, "writer", after, after, false)}},
		{name: "two in one second", cursor: after + "/7", pulls: []string{pull(8, "writer", after, after, false), pull(7, "writer", after, after, false)}, wantKey: after + "/8"},
		{name: "the oldest first", cursor: tenAM, pulls: []string{pull(8, "writer", later, later, false), pull(7, "writer", after, after, false)}, wantKey: after + "/7"},
		{name: "a stranger", cursor: tenAM, pulls: []string{pull(7, "stranger", after, after, false)}, wantCursor: after},
		{name: "a draft does not count", cursor: tenAM, pulls: []string{pull(7, "writer", after, after, true)}, wantCursor: after},
		{name: "a draft counts when chosen", cursor: tenAM, drafts: true, pulls: []string{pull(7, "writer", after, after, true)}, wantKey: after + "/7"},
		{
			name: "a draft is ready", cursor: tenAM, pulls: []string{pull(7, "writer", before, later, false)},
			events: []string{readyEvent(7, after), readyEvent(7, before)}, wantKey: after + "/7",
		},
		{
			name: "a draft that counted already is ready", cursor: tenAM, drafts: true, pulls: []string{pull(7, "writer", before, later, false)},
			events: []string{readyEvent(7, after)}, wantCursor: later,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			api := &fakeAPI{permissions: map[string]string{"writer": "write"}, events: map[string]string{
				pullsPath: "[" + strings.Join(tt.pulls, ",") + "]", eventsPath: "[" + strings.Join(tt.events, ",") + "]",
			}}
			got, err := newTestPulls(t, api.read, tt.drafts).Poll(t.Context(), tt.cursor, time.Time{})
			if err != nil || got.Item.Key != tt.wantKey || got.Cursor != tt.wantCursor {
				t.Fatalf("poll = %+v, %v; want key %q, cursor %q", got, err, tt.wantKey, tt.wantCursor)
			}
			if tt.wantKey != "" && (got.Item.Fields["branch"] != "feature" || got.Item.Fields["base"] != "develop" || got.Item.By != "writer") {
				t.Errorf("item = %+v", got.Item)
			}
		})
	}
}

func TestPullRequestsResolve(t *testing.T) {
	t.Parallel()
	open := pull(7, "writer", tenAM, tenAM, false)
	for name, tt := range map[string]struct {
		body string
		ok   bool
	}{
		"still open":     {open, true},
		"closed":         {strings.Replace(open, `"open"`, `"closed"`, 1), false},
		"other branch":   {strings.Replace(open, `"develop"`, `"main"`, 1), false},
		"a draft again":  {pull(7, "writer", tenAM, tenAM, true), false},
		"not a writer":   {pull(7, "stranger", tenAM, tenAM, false), false},
		"not valid JSON": {"{", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			api := &fakeAPI{permissions: map[string]string{"writer": "write"}, events: map[string]string{"repos/owner/repo/pulls/7": tt.body}}
			key := tenAM + "/7"
			item, err := newTestPulls(t, api.read, false).Resolve(t.Context(), key, "")
			if (err == nil) != tt.ok || tt.ok && item.Key != key {
				t.Fatalf("resolve = %+v, %v", item, err)
			}
		})
	}
}

func TestPullRequestsRecentSaysWhatDoesNotCount(t *testing.T) {
	t.Parallel()
	api := &fakeAPI{permissions: map[string]string{"writer": "write"}, events: map[string]string{pullsPath: "[" + strings.Join([]string{
		pull(9, "writer", tenAM, tenAM, false), pull(8, "writer", tenAM, tenAM, true), pull(7, "stranger", tenAM, tenAM, false),
	}, ",") + "]"}}
	items, err := newTestPulls(t, api.read, false).Recent(t.Context())
	if err != nil || len(items) != 3 || items[0].Refused != "" || items[1].Refused != triggers.RefusedDraft || items[2].Refused != triggers.RefusedAuthor {
		t.Fatalf("recent = %+v, %v", items, err)
	}
}

func TestPullRequestsErrors(t *testing.T) {
	t.Parallel()
	if _, err := NewPulls("owner", "main", false); err == nil {
		t.Error("a repository without an owner is accepted")
	}
	broken := newTestPulls(t, func(context.Context, string) ([]byte, error) { return nil, errors.New("offline") }, false)
	if _, err := broken.Poll(t.Context(), tenAM, time.Time{}); err == nil {
		t.Error("a failed read is not reported")
	}
	if _, err := broken.Poll(t.Context(), "soon", time.Time{}); err == nil {
		t.Error("a bad cursor is accepted")
	}
	if _, err := broken.Recent(t.Context()); err == nil {
		t.Error("a failed trial is not reported")
	}
	if _, err := newTestPulls(t, nil, false).Recent(t.Context()); err == nil {
		t.Error("a source without a reader is not reported")
	}
}
