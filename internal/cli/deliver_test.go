package cli

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

func TestDeliverCommandArguments(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		nil, {"--squash"}, {"t_0001", "extra"}, {"t_0001", "--squash", "--merge"}, {"t_0001", "--force"}, {"t_0001", "--push"},
		{"t_0001", "--confirm-protected"},
	} {
		if err := deliverTask(t.Context(), nil, args); ExitStatus(err) != 2 {
			t.Errorf("deliver %q = %v, want usage error", args, err)
		}
	}
}

// startDeliveryDaemon serves deliveries like the daemon does for a task whose
// base branch main is protected, and returns the requests it got.
func startDeliveryDaemon(t *testing.T, plan client.Integration) (*client.Client, *[]client.DeliverTaskRequest) {
	t.Helper()
	dir, err := os.MkdirTemp("", "gw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	requests := &[]client.DeliverTaskRequest{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /tasks/t_0001/deliver", func(w http.ResponseWriter, r *http.Request) {
		var req client.DeliverTaskRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		*requests = append(*requests, req)
		answer := plan
		switch {
		case req.DryRun:
		case req.ConfirmProtected == "main":
			answer.State = client.IntegrationDelivered
		default:
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(client.ErrorResponse{Code: "RAIL_BLOCKED", Message: "branch main is protected"})
			return
		}
		_ = json.NewEncoder(w).Encode(answer)
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() { _ = srv.Close() })
	return client.New(socket), requests
}

func TestDeliverAsksForTheProtectedBranch(t *testing.T) {
	plan := client.Integration{State: client.IntegrationPending, Into: "main", Protected: true}
	untested, delivered := plan, plan
	untested.Untested = true
	delivered.State = client.IntegrationDelivered
	unconfirmed := client.DeliverTaskRequest{KeepBranch: true}
	dryRun := client.DeliverTaskRequest{KeepBranch: true, DryRun: true}
	confirmed := client.DeliverTaskRequest{KeepBranch: true, Into: "main", ConfirmProtected: "main"}
	for _, tt := range []struct {
		name       string
		plan       client.Integration
		terminal   bool
		answer     string
		args       []string
		wantExit   int
		wantPrompt string // empty means nothing is asked
		want       []client.DeliverTaskRequest
	}{
		{"accepted", plan, true, "main\n", nil, 0, "check must pass", []client.DeliverTaskRequest{unconfirmed, dryRun, confirmed}},
		{"accepted without a check", untested, true, "main\n", nil, 0, "nothing was tested", []client.DeliverTaskRequest{unconfirmed, dryRun, confirmed}},
		{"declined", plan, true, "\n", nil, 1, "main is a protected branch", []client.DeliverTaskRequest{unconfirmed, dryRun}},
		{"yes is not the name", plan, true, "y\n", nil, 1, "main is a protected branch", []client.DeliverTaskRequest{unconfirmed, dryRun}},
		{"more than the name", plan, true, "main branch\n", nil, 1, "main is a protected branch", []client.DeliverTaskRequest{unconfirmed, dryRun}},
		{"already delivered", delivered, true, "", nil, 0, "", []client.DeliverTaskRequest{unconfirmed, dryRun}},
		{"no terminal", plan, false, "main\n", nil, 4, "", []client.DeliverTaskRequest{unconfirmed}},
		{"flag", plan, false, "", []string{"--into", "main", "--confirm-protected", "main"}, 0, "", []client.DeliverTaskRequest{confirmed}},
		{"wrong flag on a terminal", plan, true, "main\n", []string{"--confirm-protected", "mian"}, 4, "",
			[]client.DeliverTaskRequest{{KeepBranch: true, ConfirmProtected: "mian"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, requests := startDeliveryDaemon(t, tt.plan)
			var prompt strings.Builder
			stubPrompt(t, tt.terminal, tt.answer, &prompt)
			var err error
			captureStdout(t, func() { err = deliverTask(t.Context(), c, append([]string{"t_0001", "--keep-branch"}, tt.args...)) })
			if got := exitCode(err); got != tt.wantExit {
				t.Errorf("exit = %d (%v), want %d", got, err, tt.wantExit)
			}
			if !strings.Contains(prompt.String(), tt.wantPrompt) || tt.wantPrompt == "" && prompt.String() != "" {
				t.Errorf("prompt = %q, want %q", prompt.String(), tt.wantPrompt)
			}
			if !slices.Equal(*requests, tt.want) {
				t.Errorf("requests = %+v, want %+v", *requests, tt.want)
			}
		})
	}
}

func TestDeliverProtectedRequests(t *testing.T) {
	const (
		dryRun    = `{"dry_run":true}`
		confirmed = `{"into":"main","confirm_protected":"main"}`
		pending   = `{"state":"pending","into":"main","protected":true}`
	)
	tests := []struct {
		name       string
		first      canned
		second     canned
		reply      string
		wantBodies []string
		wantExit   int
		wantState  string
	}{
		{"typed the branch", canned{body: pending}, canned{body: `{"state":"delivered","into":"main","protected":true}`}, "main\n",
			[]string{dryRun, confirmed}, 0, "delivered"},
		{"typed something else", canned{body: pending}, canned{}, "y\n", []string{dryRun}, 1, ""},
		{"nothing to confirm", canned{body: `{"state":"delivered","into":"main"}`}, canned{}, "", []string{dryRun}, 0, "delivered"},
		{"the plan is refused", errorAnswer(http.StatusConflict, "RAIL_BLOCKED", "blocked"), canned{}, "", []string{dryRun}, 4, ""},
		{"the delivery is refused", canned{body: pending}, errorAnswer(http.StatusConflict, "MERGE_CONFLICT", "conflicts"), "main\n",
			[]string{dryRun, confirmed}, 4, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			first := tt.first
			first.later = []canned{tt.second}
			c, seen := startRecordingDaemon(t, map[string]canned{"POST /tasks/t_0001/deliver": first})
			var prompt strings.Builder
			stubPrompt(t, true, tt.reply, &prompt)
			got, err := deliverProtected(t.Context(), c, "t_0001", client.DeliverTaskRequest{})
			if exitCode(err) != tt.wantExit || got.State != tt.wantState {
				t.Fatalf("state = %q, err = %v (exit %d), want %q and exit %d", got.State, err, exitCode(err), tt.wantState, tt.wantExit)
			}
			var bodies []string
			for _, r := range seen() {
				if r.Method != http.MethodPost || r.URI != "/tasks/t_0001/deliver" {
					t.Errorf("request = %+v, want POST /tasks/t_0001/deliver", r)
				}
				bodies = append(bodies, r.Body)
			}
			if !slices.Equal(bodies, tt.wantBodies) {
				t.Errorf("bodies = %q, want %q", bodies, tt.wantBodies)
			}
		})
	}
}
