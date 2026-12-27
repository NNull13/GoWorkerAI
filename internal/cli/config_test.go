package cli

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// olderDaemon is how a daemon answers a route that it does not have.
var olderDaemon = canned{status: http.StatusNotFound, body: "404 page not found\n"}

func TestApplyAsksForConfirmation(t *testing.T) {
	refused := canned{status: http.StatusConflict, body: `{"code":"AUTHORITY_CONFIRMATION","message":"review it","changes":["dispatch/max_slots","dispatch/project/shop","profile/dev","workflow/implement/shop","rails/implement/shop/diff.max_lines"],"stops":["t_0007"]}`}
	for _, tt := range []struct {
		name     string
		tty      bool
		reply    string
		args     []string
		wantPuts int
		wantExit int
	}{
		{"accepted", true, "y\n", nil, 2, 0},
		{"accepted with repin", true, "y\n", []string{"--repin"}, 2, 0},
		{"refused", true, "\n", nil, 1, 1},
		{"no answer", true, "", nil, 1, 1},
		{"without a terminal", false, "", nil, 1, 4},
	} {
		t.Run(tt.name, func(t *testing.T) {
			first := refused
			first.later = []canned{{body: `{"id":"rev2"}`}}
			c, seen := startRecordingDaemon(t, map[string]canned{
				"GET /config": {body: `{"id":"rev1"}`}, "POST /config": first, "PUT /config": first, "POST /config/preview": olderDaemon,
			})
			var prompt strings.Builder
			stubPrompt(t, tt.tty, tt.reply, &prompt)
			err := applyConfig(t.Context(), c, []byte(`{}`), workflows.Catalog{}, tt.args)
			if exitCode(err) != tt.wantExit {
				t.Fatalf("err = %v (exit %d), want exit %d", err, exitCode(err), tt.wantExit)
			}
			var bodies []string
			for _, r := range seen() {
				if r.Method != http.MethodGet && r.URI != "/config/preview" {
					bodies = append(bodies, r.Body)
					if strings.Contains(r.Body, `"repin":true`) != (len(tt.args) > 0) {
						t.Errorf("unexpected repin choice in %s", r.Body)
					}
				}
			}
			if len(bodies) != tt.wantPuts || strings.Contains(bodies[0], `"confirm":true`) {
				t.Fatalf("published %q, want %d requests, the first without confirmation", bodies, tt.wantPuts)
			}
			if tt.wantPuts == 2 && !strings.Contains(bodies[1], `"confirm":true`) {
				t.Errorf("second request = %s, want it confirmed", bodies[1])
			}
			for _, want := range []string{"more tasks at once (max_slots)", "project shop: more tasks at once", "profile dev: ", "flow implement in project shop: ", "the rule diff.max_lines allows more", "t_0007", "--repin", "[y/N]"} {
				if strings.Contains(prompt.String(), want) != tt.tty {
					t.Errorf("prompt = %q, want %q in it = %t", prompt.String(), want, tt.tty)
				}
			}
		})
	}
}

func TestApplyWarnsAboutTasksWithoutTheirWorkflow(t *testing.T) {
	c, _ := startRecordingDaemon(t, map[string]canned{
		"GET /config": {body: `{"id":"rev1"}`}, "POST /config": {body: `{"id":"rev2"}`}, "POST /config/preview": olderDaemon,
		"GET /tasks": {body: `{"tasks":[
			{"id":"t_0001","project":"shop","workflow":"gone","status":"awaiting_approval"},
			{"id":"t_0002","project":"shop","workflow":"gone","status":"succeeded"},
			{"id":"t_0003","project":"shop","workflow":"parallel/gone/s/b/b","status":"running"},
			{"id":"t_0004","project":"shop","workflow":"kept","status":"running"}]}`},
	})
	next := workflows.Catalog{Workflows: map[string]workflows.Workflow{"kept": {}}}
	stderr := captureStderr(t, func() {
		if err := applyConfig(t.Context(), c, []byte(`{}`), next, nil); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(stderr, "without their workflow: t_0001;") {
		t.Errorf("stderr = %q", stderr)
	}
}

const previewBody = `{"active":"rev1","authority":["profile/dev","workflow/fix/shop"],"stops":["t_0007"],"changes":[
	{"kind":"changed","thing":"profile","name":"dev","field":"access","old":"edit","new":"edit_and_run","permission":true},
	{"kind":"changed","thing":"step","name":"build","workflow":"fix","field":"prompt","old":"Fix it.","new":"Fix it well.","permission":false}]}`

func TestDiffPublishesNothing(t *testing.T) {
	for _, tt := range []struct {
		name string
		text bool
		want []string
	}{
		{"for a program", false, []string{`"active":"rev1"`, `"stops":["t_0007"]`, `"warnings":[]`, `"permission":true`}},
		{"for a person", true, []string{"Permissions and rules\n", "t_0007", "--repin"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, seen := startRecordingDaemon(t, map[string]canned{"POST /config/preview": {body: previewBody}})
			ctx := context.WithValue(t.Context(), outputKey{}, output{text: tt.text})
			var err error
			out := captureStdout(t, func() { err = diffConfig(ctx, c, []byte(`{}`), workflows.Catalog{}, nil) })
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tt.want {
				if !strings.Contains(out, want) {
					t.Errorf("output = %q, want %q in it", out, want)
				}
			}
			if slices.ContainsFunc(seen(), func(r recorded) bool { return r.URI == "/config" }) {
				t.Error("it published the configuration")
			}
		})
	}
	c, _ := startRecordingDaemon(t, map[string]canned{"POST /config/preview": olderDaemon})
	if err := diffConfig(t.Context(), c, []byte(`{}`), workflows.Catalog{}, nil); err == nil || !strings.Contains(err.Error(), "restart it") {
		t.Errorf("with an older daemon: %v", err)
	}
	if err := diffConfig(t.Context(), c, []byte(`{}`), workflows.Catalog{}, []string{"--yes"}); exitCode(err) != 2 {
		t.Errorf("with an unknown flag: %v", err)
	}
}

func TestApplyShowsWhatItPublishes(t *testing.T) {
	refused := canned{status: http.StatusConflict, body: `{"code":"AUTHORITY_CONFIRMATION","message":"review it","changes":["profile/dev","workflow/fix/shop"],"stops":["t_0007"]}`}
	for _, tt := range []struct {
		name     string
		tty      bool
		text     bool
		args     []string
		wantExit int
	}{
		{"asks once it was shown", true, true, nil, 0},
		{"asks also a person who wants JSON", true, false, nil, 0},
		{"without a terminal", false, false, []string{"--yes"}, 0},
		{"without a terminal or a confirmation", false, false, nil, 4},
	} {
		t.Run(tt.name, func(t *testing.T) {
			publish := refused
			publish.later = []canned{{body: `{"id":"rev2"}`}}
			if slices.Contains(tt.args, "--yes") {
				publish = canned{body: `{"id":"rev2"}`}
			}
			c, seen := startRecordingDaemon(t, map[string]canned{"POST /config/preview": {body: previewBody}, "POST /config": publish})
			var prompt strings.Builder
			stubPrompt(t, tt.tty, "y\n", &prompt)
			ctx := context.WithValue(t.Context(), outputKey{}, output{text: tt.text})
			var err error
			out := captureStdout(t, func() { err = applyConfig(ctx, c, []byte(`{}`), workflows.Catalog{}, tt.args) })
			if exitCode(err) != tt.wantExit {
				t.Fatalf("err = %v (exit %d), want exit %d", err, exitCode(err), tt.wantExit)
			}
			if shown := strings.Count(prompt.String(), "profile dev"); shown != strings.Count(prompt.String(), "t_0007") || (shown == 1) != tt.tty {
				t.Errorf("prompt = %q, want the change once at a terminal", prompt.String())
			}
			if tt.wantExit == 0 && !strings.Contains(out, "rev2") {
				t.Errorf("output = %q, want the revision in it", out)
			}
			for _, r := range seen() {
				if r.URI == "/config" && (r.Method != http.MethodPost || !strings.Contains(r.Body, `"expected":"rev1"`)) {
					t.Errorf("request = %s %s, want the publication over what was compared", r.Method, r.Body)
				}
			}
		})
	}
}
