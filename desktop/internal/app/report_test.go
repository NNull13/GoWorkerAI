package app

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/desktop/internal/daemon"
	"github.com/NNull13/GoWorkerAI/v2/client"
)

func TestTaskReportRoute(t *testing.T) {
	in, out := int64(100), int64(20)
	rec := &recorder{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /tasks/{id}/report", func(w http.ResponseWriter, r *http.Request) {
		rec.add(r, "")
		if r.PathValue("id") != "t_0001" {
			reply(w, http.StatusNotFound, map[string]string{"code": "NOT_FOUND", "message": "task not found"})
			return
		}
		reply(w, http.StatusOK, client.TaskReport{
			Task:      client.ReportTask{ID: "t_0001", Workflow: "coordinate", Status: client.TaskSucceeded},
			Steps:     []client.ReportStep{{StepID: "plan", Member: "ada", DurationMS: 2000, TokensIn: &in, TokensOut: &out}},
			Totals:    client.ReportTotals{Tasks: 1, Steps: 1, TokensIn: &in, TokensOut: &out},
			Truncated: true,
		})
	})
	dir := stubDaemon(t, mux)
	api := client.New(client.SocketPath(dir))
	t.Cleanup(api.CloseIdleConnections)
	b := NewClientBackend(api, daemon.Outage{})

	report, err := b.TaskReport(t.Context(), "t_0001")
	if err != nil || report.Task.ID != "t_0001" || !report.Truncated || len(report.Steps) != 1 {
		t.Fatalf("report = %+v, %v", report, err)
	}
	var apiErr *apiError
	if _, err := b.TaskReport(t.Context(), "t_9999"); !errors.As(err, &apiErr) || apiErr.Code != "NOT_FOUND" || apiErr.status != http.StatusNotFound {
		t.Fatalf("missing report error = %#v", err)
	}

	h := NewAssetHandler(http.NotFoundHandler(), b, nil, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tasks/t_0001/report", http.NoBody))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"truncated":true`) || !strings.Contains(w.Body.String(), `"member":"ada"`) {
		t.Fatalf("GET report = %d %s", w.Code, w.Body.String())
	}
	if !rec.has("GET /tasks/t_0001/report") {
		t.Fatalf("requests = %v", rec.reqs)
	}
}
