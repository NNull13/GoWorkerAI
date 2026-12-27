package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/NNull13/GoWorkerAI/desktop/internal/daemon"
	"github.com/NNull13/GoWorkerAI/v2/client"
)

func int64Ptr(v int64) *int64 { return &v }

func TestTeamBackendMappingMatchesCLI(t *testing.T) {
	fixture := client.TeamResponse{
		Members: []client.TeamMember{
			{
				Name:        "ada",
				Role:        "Engineer",
				Description: "Implements requested changes.",
				Profile:     "dev",
				Adapter:     "claude",
				Model:       "sonnet",
				Access:      "edit_and_run",
				Network:     false,
				Tools:       []string{"task.status"},
				MCP:         []string{"docs"},
				Skills:      []string{"review"},
				Usage7d:     client.TeamUsage{TokensIn: int64Ptr(1200), TokensOut: int64Ptr(340), CostMicroUSD: int64Ptr(5000)},
				MaxParallel: 2,
				Running:     []string{"t_0001"},
				Queued:      []string{"t_0003", "t_0004"},
			},
			{
				Name:        "zoe",
				Role:        "Observer",
				Description: "Watches checks and summarizes.",
				Profile:     "ops",
				Adapter:     "fake",
				Model:       "",
				Access:      "read_only",
				Network:     true,
				Tools:       nil,
				MCP:         nil,
				Skills:      nil,
			},
		},
	}

	rec := &recorder{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /team", func(w http.ResponseWriter, r *http.Request) {
		rec.add(r, "")
		reply(w, http.StatusOK, fixture)
	})
	dir := stubDaemon(t, mux)
	daemonClient := client.New(client.SocketPath(dir))
	t.Cleanup(daemonClient.CloseIdleConnections)
	b := NewClientBackend(daemonClient, daemon.Outage{})

	h := newTestHandler(t, b)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/team", http.NoBody))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /team = %d %s", w.Code, w.Body.String())
	}

	var got teamView
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Members) != 2 {
		t.Fatalf("members = %d, want 2", len(got.Members))
	}
	ada := got.Members[0]
	if ada.Name != "ada" || ada.Role != "Engineer" || ada.Adapter != "claude" || ada.Model != "sonnet" ||
		ada.Access != "edit_and_run" || !slices.Equal(ada.Tools, []string{"task.status"}) ||
		!slices.Equal(ada.MCP, []string{"docs"}) || !slices.Equal(ada.Skills, []string{"review"}) ||
		ada.MaxParallel != 2 || !slices.Equal(ada.Running, []string{"t_0001"}) ||
		!slices.Equal(ada.Queued, []string{"t_0003", "t_0004"}) {
		t.Fatalf("unexpected ada view: %+v", ada)
	}
	zoe := got.Members[1]
	if zoe.Name != "zoe" || zoe.Role != "Observer" || zoe.Adapter != "fake" || zoe.Model != "" ||
		zoe.Access != "read_only" || zoe.Tools == nil || zoe.MCP == nil || zoe.Skills == nil ||
		zoe.Running == nil || zoe.Queued == nil {
		t.Fatalf("unexpected zoe view: %+v", zoe)
	}
}
