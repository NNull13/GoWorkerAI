package cli

import (
	"net/http"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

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
				"GET /config": {body: `{"id":"rev1"}`}, "POST /config": first, "PUT /config": first,
			})
			var prompt strings.Builder
			stubPrompt(t, tt.tty, tt.reply, &prompt)
			err := applyConfig(t.Context(), c, []byte(`{}`), workflows.Catalog{}, tt.args)
			if exitCode(err) != tt.wantExit {
				t.Fatalf("err = %v (exit %d), want exit %d", err, exitCode(err), tt.wantExit)
			}
			var bodies []string
			for _, r := range seen() {
				if r.Method != http.MethodGet {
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
		"GET /config": {body: `{"id":"rev1"}`}, "POST /config": {body: `{"id":"rev2"}`},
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
