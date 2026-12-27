package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
)

func TestLogOptions(t *testing.T) {
	t.Parallel()
	zero, one := 0, 1
	tests := []struct {
		name    string
		query   string
		want    client.TaskLogOptions
		wantErr bool
	}{
		{"step only", "step=implement", client.TaskLogOptions{Step: "implement"}, false},
		{"every option", "step=implement&round=2&repair=1&tail=100", client.TaskLogOptions{Step: "implement", Round: 2, Repair: &one, Tail: 100}, false},
		{"original run", "step=implement&repair=0", client.TaskLogOptions{Step: "implement", Repair: &zero}, false},
		{"empty step", "step=", client.TaskLogOptions{}, true},
		{"round zero", "step=a&round=0", client.TaskLogOptions{}, true},
		{"negative repair", "step=a&repair=-1", client.TaskLogOptions{}, true},
		{"tail zero", "step=a&tail=0", client.TaskLogOptions{}, true},
		{"tail not a number", "step=a&tail=big", client.TaskLogOptions{}, true},
		{"repeated step", "step=a&step=b", client.TaskLogOptions{}, true},
		{"unknown parameter", "step=a&path=/etc/passwd", client.TaskLogOptions{}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			query, err := url.ParseQuery(tt.query)
			if err != nil {
				t.Fatal(err)
			}
			got, err := logOptions(query)
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, want error %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if got.Step != tt.want.Step || got.Round != tt.want.Round || got.Tail != tt.want.Tail ||
				(got.Repair == nil) != (tt.want.Repair == nil) || got.Repair != nil && *got.Repair != *tt.want.Repair {
				t.Fatalf("options = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestTaskLogsRefusesBadQueriesBeforeReading(t *testing.T) {
	t.Parallel()
	for _, target := range []string{
		"/tasks/t_0001/logs?round=1",
		"/tasks/t_0001/logs?tail=10",
		"/tasks/t_0001/logs?other=1",
		"/tasks/t_0001/logs?step=a&round=x",
	} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			response := httptest.NewRecorder()
			NewHandler(hub.New(hub.Deps{}), nil, testOperatorToken).ServeHTTP(response, operatorRequest(http.MethodGet, target, nil))
			if response.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body %s", response.Code, response.Body)
			}
		})
	}
}
