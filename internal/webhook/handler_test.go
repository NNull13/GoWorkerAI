package webhook

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const inboxTrigger = `"inbox":{"source":"webhook","project":"repo","limits":{"max_per_day":100},"sample":{"title":"Example"},
	"target":{"workflow":"review","inputs":{"brief":"{{.data.title}}"}}}`

// fixture is a hub with a webhook trigger that has a key, over a real store.
type fixture struct {
	*hub.Hub
	t   *testing.T
	db  *sqlite.Store
	now time.Time
	key string
	h   *handler
}

func newFixture(t *testing.T, webhooks, definitions string) *fixture {
	t.Helper()
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	f := &fixture{t: t, db: db, now: time.Unix(standardTime, 0).UTC()}
	f.Hub = hub.New(hub.Deps{Store: db, Specs: manifest.Adapters{{Name: "fake"}}, StateDir: t.TempDir(), Now: func() time.Time { return f.now }})
	f.publish(webhooks, definitions)
	if f.key, err = f.CreateWebhookKey(t.Context(), "inbox"); err != nil {
		t.Fatal(err)
	}
	f.h = newHandler(f.Hub, func() time.Time { return f.now })
	return f
}

func (f *fixture) publish(webhooks, definitions string) {
	f.t.Helper()
	expected := "none"
	if active, err := f.db.Active(f.t.Context()); err == nil {
		expected = active.ID
	}
	if webhooks != "" {
		webhooks = `"webhooks":` + webhooks + `,`
	}
	config := fmt.Appendf(nil, `{"apiVersion":"goworker/v1",%s"projects":{"repo":{"root":"/repo"}},"profiles":{"agent":{"adapter":"fake"}},
		"workflows":{"review":{"projects":["repo"],"inputs":{"brief":{"type":"string","required":true,"max_bytes":200}},"steps":[{"id":"review","type":"agent","profile":"agent"}]}},
		"triggers":{%s}}`, webhooks, definitions)
	if _, err := f.Publish(f.t.Context(), config, expected, true); err != nil {
		f.t.Fatal(err)
	}
}

// send posts a request with the key and returns its status and code.
func (f *fixture) send(body string, change func(*http.Request)) (status int, code string) {
	f.t.Helper()
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8765/hooks/inbox", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+f.key)
	r.Header.Set("Content-Type", "application/json")
	if change != nil {
		change(r)
	}
	settings, _, err := f.Webhooks(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	w := httptest.NewRecorder()
	f.h.limitedTo(settings).ServeHTTP(w, r)
	var got struct {
		Code      string
		Duplicate bool
	}
	if w.Header().Get("Content-Type") == "application/json" {
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			f.t.Fatal(err)
		}
	}
	if strings.Contains(w.Body.String(), f.key) || strings.Contains(w.Body.String(), "t_0") {
		f.t.Errorf("the answer tells too much: %s", w.Body)
	}
	if (w.Code == http.StatusTooManyRequests || w.Code == http.StatusServiceUnavailable) != (w.Header().Get("Retry-After") != "") {
		f.t.Errorf("status %d with Retry-After %q", w.Code, w.Header().Get("Retry-After"))
	}
	if got.Duplicate {
		return w.Code, "duplicate"
	}
	return w.Code, got.Code
}

func (f *fixture) want(status int, code string, got int, gotCode string) {
	f.t.Helper()
	if got != status || gotCode != code {
		f.t.Fatalf("answer = %d %s, want %d %s", got, gotCode, status, code)
	}
}

func (f *fixture) briefs() []string {
	f.t.Helper()
	items, err := f.db.List(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	briefs := make([]string, len(items))
	for i, task := range items {
		briefs[i] = string(task.Inputs)
	}
	return briefs
}

func TestHandlerAnswers(t *testing.T) {
	t.Parallel()
	const invoice = `{"title":"Invoice 7"}`
	header := func(name, value string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set(name, value) }
	}
	path := func(value string) func(*http.Request) {
		return func(r *http.Request) { r.URL.Path = value }
	}
	for _, tt := range []struct {
		name, body string
		change     func(*http.Request)
		status     int
		code       string
		starts     int
	}{
		{"a request with its key", invoice, nil, http.StatusAccepted, "", 1},
		{"no key", invoice, func(r *http.Request) { r.Header.Del("Authorization") }, http.StatusUnauthorized, "KEY_REQUIRED", 0},
		{"another key", invoice, header("Authorization", "Bearer whsec_x"), http.StatusUnauthorized, "KEY_REQUIRED", 0},
		{"another key, before its body is read", strings.Repeat("x", maxBody+1), header("Authorization", "Bearer whsec_x"), http.StatusUnauthorized, "KEY_REQUIRED", 0},
		{"a signature of another key", invoice, func(r *http.Request) {
			r.Header.Del("Authorization")
			r.Header.Set("X-Hub-Signature-256", gitHubSignature)
		}, http.StatusUnauthorized, "KEY_REQUIRED", 0},
		{"the key in the address", invoice, func(r *http.Request) {
			r.URL.RawQuery = "key=" + strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			r.Header.Del("Authorization")
		}, http.StatusUnauthorized, "KEY_REQUIRED", 0},
		{"a trigger without key", invoice, path("/hooks/other"), http.StatusUnauthorized, "KEY_REQUIRED", 0},
		{"no such trigger", invoice, path("/hooks/nope"), http.StatusUnauthorized, "KEY_REQUIRED", 0},
		{"a trigger of another source", invoice, path("/hooks/button"), http.StatusUnauthorized, "KEY_REQUIRED", 0},
		{"the API of the daemon", "", path("/tasks"), http.StatusNotFound, "", 0},
		{"a read", "", func(r *http.Request) { r.Method = http.MethodGet }, http.StatusMethodNotAllowed, "", 0},
		{"an address that was not published", invoice, func(r *http.Request) { r.Host = "x.example.com" }, http.StatusMisdirectedRequest, "WRONG_ADDRESS", 0},
		{"broken JSON", `{"title":`, nil, http.StatusBadRequest, "INVALID_REQUEST", 0},
		{"a field that the text needs is missing", `{"name":"x"}`, nil, http.StatusUnprocessableEntity, "INVALID_INPUTS", 0},
		{"too large", `{"title":"` + strings.Repeat("x", maxBody) + `"}`, nil, http.StatusRequestEntityTooLarge, "TOO_LARGE", 0},
		{"the test of GitHub", `{}`, header("X-GitHub-Event", "ping"), http.StatusAccepted, "", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, `{"reach":"computer"}`, inboxTrigger+`,`+strings.Replace(inboxTrigger, "inbox", "other", 1)+`,
				"button":{"source":"fire","project":"repo","sample":{"title":"x"},"target":{"workflow":"review","inputs":{"brief":"{{.data.title}}"}}}`)
			status, code := f.send(tt.body, tt.change)
			f.want(tt.status, tt.code, status, code)
			if got := f.briefs(); len(got) != tt.starts {
				t.Fatalf("tasks = %q, want %d", got, tt.starts)
			}
			// Whatever a stranger asks for leaves nothing behind.
			for _, id := range []string{"nope", "other", "button"} {
				if last, ok := f.h.lastRefusal(id); ok {
					t.Fatalf("%s remembers %q", id, last.reason)
				}
			}
		})
	}
}

func TestHandlerStartsEachRequestOnce(t *testing.T) {
	f := newFixture(t, `{"reach":"computer"}`, inboxTrigger)
	signed := func(header http.Header) func(*http.Request) {
		return func(r *http.Request) {
			r.Header.Del("Authorization")
			for name, values := range header {
				r.Header[name] = values
			}
		}
	}
	gitHub := func(body, event string) func(*http.Request) {
		return signed(http.Header{"X-Hub-Signature-256": {"sha256=" + hex.EncodeToString(sign([]byte(f.key), []byte(body)))}, "X-Github-Event": {event}})
	}
	idempotent := func(r *http.Request) { r.Header.Set("Idempotency-Key", "one") }

	expect := func(body string, change func(*http.Request), status int, code string, total int) {
		t.Helper()
		got, gotCode := f.send(body, change)
		f.want(status, code, got, gotCode)
		if briefs := f.briefs(); len(briefs) != total {
			t.Fatalf("tasks = %q, want %d", briefs, total)
		}
	}
	expect(`{"title":"a"}`, nil, http.StatusAccepted, "", 1)
	expect(`{"title":"a"}`, nil, http.StatusAccepted, "", 2)
	expect(`{"title":"a"}`, idempotent, http.StatusAccepted, "", 3)
	expect(`{"title":"a"}`, idempotent, http.StatusAccepted, "duplicate", 3)
	expect(`{"title":"b"}`, idempotent, http.StatusConflict, "CONFLICT", 3)
	expect(`{"title":"g"}`, gitHub(`{"title":"g"}`, "issues"), http.StatusAccepted, "", 4)
	// Nothing outside the signature makes a captured request new.
	expect(`{"title":"g"}`, gitHub(`{"title":"g"}`, "push"), http.StatusAccepted, "duplicate", 4)

	key := standardKey
	f.h.hub = fixedKey{f.Hub, key}
	expect(standardBody, signed(standardHeader()), http.StatusAccepted, "", 5)
	expect(standardBody, signed(standardHeader()), http.StatusAccepted, "duplicate", 5)
	f.now = f.now.Add(maxClockSkew + time.Second)
	expect(standardBody, signed(standardHeader()), http.StatusUnauthorized, "WRONG_TIME", 5)
}

// fixedKey is a hub whose triggers have a known key.
type fixedKey struct {
	Hub
	key string
}

func (f fixedKey) WebhookKey(string) (string, error) { return f.key, nil }

func TestHandlerLimitsAndPauses(t *testing.T) {
	const body = `{"title":"x"}`
	limited := strings.Replace(inboxTrigger, `"max_per_day":100`, `"max_per_hour":1`, 1)
	f := newFixture(t, `{"reach":"computer"}`, limited)
	expect := func(status int, code, refused string) {
		t.Helper()
		got, gotCode := f.send(body, nil)
		f.want(status, code, got, gotCode)
		if last, _ := f.h.lastRefusal("inbox"); last.reason != refused {
			t.Fatalf("last refusal = %q, want %q", last.reason, refused)
		}
	}
	events := func() int {
		t.Helper()
		list, err := f.db.TriggerEvents(t.Context(), "inbox", 1000)
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	expect(http.StatusAccepted, "", "")
	before := events()
	for range maxPerMinute - 1 {
		expect(http.StatusTooManyRequests, "LIMIT", refusedLimit)
	}
	f.now = f.now.Add(time.Minute - time.Second)
	expect(http.StatusTooManyRequests, "LIMIT", refusedLimit)
	if got := events(); got != before {
		t.Fatalf("refused requests wrote %d events", got-before)
	}

	f.now = f.now.Add(time.Hour)
	if err := f.PauseTrigger(t.Context(), "inbox", true); err != nil {
		t.Fatal(err)
	}
	expect(http.StatusServiceUnavailable, "PAUSED", refusedPaused)
	if err := f.PauseTrigger(t.Context(), "inbox", false); err != nil {
		t.Fatal(err)
	}
	expect(http.StatusAccepted, "", refusedPaused)
}

func TestHandlerStopsAFloodOfRequests(t *testing.T) {
	f := newFixture(t, `{"reach":"computer"}`, inboxTrigger)
	ping := func(r *http.Request) { r.Header.Set("X-GitHub-Event", "ping") }
	for range maxPerMinute {
		status, code := f.send("", ping)
		f.want(http.StatusAccepted, "", status, code)
	}
	status, code := f.send("", ping)
	f.want(http.StatusTooManyRequests, "LIMIT", status, code)

	now := f.now
	h := newHandler(nil, nil)
	for i := range maxPerMinute {
		if !h.allow("a", now.Add(time.Duration(i)*time.Millisecond)) {
			t.Fatalf("refused request %d", i+1)
		}
	}
	for _, tt := range []struct {
		name, id string
		after    time.Duration
		want     bool
	}{
		{"one more", "a", time.Second, false},
		{"another trigger", "b", time.Second, true},
		{"a minute later", "a", time.Minute + time.Second, true},
	} {
		if got := h.allow(tt.id, now.Add(tt.after)); got != tt.want {
			t.Errorf("%s: allowed = %t, want %t", tt.name, got, tt.want)
		}
	}
}

func TestHandlerFollowsTheConfiguration(t *testing.T) {
	const body = `{"title":"release"}`
	f := newFixture(t, `{"reach":"outside","public_url":"https://name.example.com"}`, strings.Replace(inboxTrigger, `"sample"`,
		`"conditions":{"rules":[{"field":"text","is":"contains","value":"release"}]},"sample"`, 1))
	outside := func(r *http.Request) { r.Host = "Name.example.com:443" }
	status, code := f.send(body, outside)
	f.want(http.StatusAccepted, "", status, code)
	status, code = f.send(`{"title":"typo"}`, outside)
	f.want(http.StatusAccepted, "", status, code)
	if got := f.briefs(); len(got) != 1 {
		t.Fatalf("tasks = %q, want only the one that meets the conditions", got)
	}

	// A new key ends the old one at once.
	old := f.key
	var err error
	if f.key, err = f.CreateWebhookKey(t.Context(), "inbox"); err != nil || f.key == old {
		t.Fatalf("new key = %v", err)
	}
	status, code = f.send(body, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+old) })
	f.want(http.StatusUnauthorized, "KEY_REQUIRED", status, code)
	status, code = f.send(body, nil)
	f.want(http.StatusAccepted, "", status, code)

	// Off means off, also for a request that was already on its way.
	f.publish("", inboxTrigger)
	status, code = f.send(body, nil)
	f.want(http.StatusUnauthorized, "KEY_REQUIRED", status, code)
}

// brokenHub fails in ways that a sender must not see.
type brokenHub struct{ Hub }

func (brokenHub) Webhooks(context.Context) (workflows.Webhooks, []string, error) {
	return workflows.Webhooks{}, nil, storage.ErrConflict
}
func (brokenHub) WebhookKey(string) (string, error) { return "", errors.New("open /home/ana/key") }

func TestHandlerHidesItsProblems(t *testing.T) {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/hooks/inbox", http.NoBody)
	newHandler(brokenHub{}, time.Now).limitedTo(workflows.Webhooks{}).ServeHTTP(w, r)
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "ana") {
		t.Fatalf("answer = %d %s", w.Code, w.Body)
	}
}

func TestOwnHost(t *testing.T) {
	t.Parallel()
	computer := workflows.Webhooks{Reach: workflows.ReachComputer}
	network := workflows.Webhooks{Reach: workflows.ReachNetwork}
	outside := workflows.Webhooks{Reach: workflows.ReachOutside, PublicURL: "https://Name.example.com:8443"}
	for _, tt := range []struct {
		host                       string
		computer, network, outside bool
	}{
		{"127.0.0.1:8765", true, true, true},
		{"[::1]:8765", true, true, true},
		{"LocalHost:8765", true, true, true},
		{"192.168.1.5:8765", false, true, false},
		{"[fe80::1]", false, true, false},
		{"My-Mac.local", false, true, false},
		{"name.example.com", false, false, true},
		{"NAME.example.com:443", false, false, true},
		{"[fd7a:115c:a1e0::1]:8765", false, true, false},
		{"100.64.0.1:8765", false, false, false},
		// The server where a tunnel ends, by its address.
		{"203.0.113.5:8080", false, false, false},
		{"other.example.com", false, false, false},
		{"name.example.com.evil.com", false, false, false},
		{"127.0.0.1.evil.com", false, false, false},
		{"xlocal", false, false, false},
		{"", false, false, false},
	} {
		for _, reach := range []struct {
			settings workflows.Webhooks
			want     bool
		}{{computer, tt.computer}, {network, tt.network}, {outside, tt.outside}} {
			if got := ownHost(tt.host, reach.settings); got != reach.want {
				t.Errorf("%s: ownHost(%q) = %t, want %t", reach.settings.Reach, tt.host, got, reach.want)
			}
		}
	}
}
