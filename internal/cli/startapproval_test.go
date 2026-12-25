package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

func TestStartApprovalCommands(t *testing.T) {
	waiting, err := json.Marshal(client.Task{ID: "t_0002", Status: client.TaskPaused, Reason: client.PauseStartApproval})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name     string
		args     []string
		wantExit int
		want     recorded
	}{
		{"on", []string{"start-approval", "on"}, 0, recorded{Method: "POST", URI: "/start-approval", Body: `{"on":true}`}},
		{"off", []string{"start-approval", "off"}, 0, recorded{Method: "POST", URI: "/start-approval", Body: `{"on":false}`}},
		{"unknown", []string{"start-approval", "maybe"}, 2, recorded{}},
		// There is no change to read yet, so it asks for no hash.
		{"approve", []string{"approve", "t_0002"}, 0, recorded{Method: "POST", URI: "/tasks/t_0002/start", Body: `{"decision":"approve"}`}},
		{"reject", []string{"reject", "t_0002", "--reason", "too big"}, 0, recorded{Method: "POST", URI: "/tasks/t_0002/start", Body: `{"decision":"reject","reason":"too big"}`}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, seen := startRecordingDaemon(t, map[string]canned{
				"POST /start-approval":     {body: `{"on":true}`},
				"GET /approvals":           {body: `{"approvals":[]}`},
				"GET /tasks/t_0002":        {body: string(waiting)},
				"POST /tasks/t_0002/start": {body: string(waiting)},
			})
			stubPrompt(t, false, "", io.Discard)
			var err error
			captureStdout(t, func() { err = Run(t.Context(), Deps{}, c, tt.args, "") })
			if got := exitCode(err); got != tt.wantExit {
				t.Fatalf("exit = %d (%v), want %d", got, err, tt.wantExit)
			}
			var sent []recorded
			for _, request := range seen() {
				if request.Method == http.MethodPost {
					sent = append(sent, request)
				}
			}
			var want []recorded
			if tt.want.URI != "" {
				want = []recorded{tt.want}
			}
			if !slices.Equal(sent, want) {
				t.Errorf("requests = %+v, want %+v", sent, want)
			}
		})
	}
}
