package main

import (
	"bytes"
	"context"
	"errors"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/api"
	"github.com/NNull13/GoWorkerAI/v2/internal/cli"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestServeRequiresDependencies(t *testing.T) {
	deps := daemonDeps(t.TempDir())
	deps.NewAgent = nil
	if err := serve(t.Context(), deps); err == nil {
		t.Fatal("serve accepted missing dependencies")
	}
}

func TestExplainFullDisk(t *testing.T) {
	cause := errors.New("disk I/O error (4874)")
	for _, tt := range []struct {
		name string
		free uint64
		want string
	}{
		{"full", 3 << 20, "the disk that holds /state is full (3 MiB free); free some space and start the daemon again: disk I/O error (4874)"},
		{"with space", minFreeSpace, "disk I/O error (4874)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := explainFullDisk(cause, "/state", tt.free); err.Error() != tt.want || !errors.Is(err, cause) {
				t.Errorf("error = %q, want %q", err, tt.want)
			}
		})
	}
	if free := freeSpace(t.TempDir()); free == 0 || free == math.MaxUint64 {
		t.Errorf("free space of a real directory = %d", free)
	}
}

func TestServeOwnsPrivateSocket(t *testing.T) {
	d := startDaemonTest(t)
	for path, mode := range map[string]os.FileMode{
		d.state:                               0o700,
		client.SocketPath(d.state):            0o600,
		client.OperatorTokenPath(d.state):     0o600,
		filepath.Join(d.state, "daemon.lock"): 0o600,
	} {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != mode {
			t.Errorf("%s permissions = %v, want %v", filepath.Base(path), info.Mode().Perm(), mode)
		}
	}
	err := serve(t.Context(), daemonDeps(d.state))
	if err == nil || !strings.Contains(err.Error(), "a daemon already runs for the state directory") || strings.Contains(err.Error(), "resource temporarily unavailable") {
		t.Fatalf("second serve = %v, want lock failure", err)
	}
	d.call(t, http.MethodGet, "/tasks", nil, http.StatusOK, nil)

	d.stop()
	if _, err := os.Lstat(client.OperatorTokenPath(d.state)); !os.IsNotExist(err) {
		t.Fatalf("operator token after shutdown = %v, want it removed", err)
	}
	socket := client.SocketPath(d.state)
	if _, err := os.Lstat(socket); !os.IsNotExist(err) {
		t.Fatalf("socket after shutdown = %v, want it removed", err)
	}
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	if err := stale.Close(); err != nil {
		t.Fatal(err)
	}
	d.start(t)
	d.call(t, http.MethodGet, "/tasks", nil, http.StatusOK, nil)
}

func TestWriteOperatorTokenReplacesThePreviousToken(t *testing.T) {
	dir := t.TempDir()
	path := client.OperatorTokenPath(dir)
	if err := os.WriteFile(path, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	first, err := writeOperatorToken(dir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := writeOperatorToken(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 64 || first == second {
		t.Fatalf("tokens = %q, %q; want two distinct 32-byte hex tokens", first, second)
	}
	raw, err := os.ReadFile(path)
	if err != nil || strings.TrimSpace(string(raw)) != second {
		t.Fatalf("token file = %q, %v; want %q", raw, err, second)
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("token file mode = %v, %v", info, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("state directory entries = %v, %v; want only the token", entries, err)
	}
	if _, err := writeOperatorToken(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("writeOperatorToken succeeded in a missing directory")
	}
}

func TestRemoveOperatorToken(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		contents *string
		wantKept bool
	}{
		{name: "own token removed", contents: ptr("mine\n")},
		{name: "replaced token kept", contents: ptr("theirs\n"), wantKept: true},
		{name: "missing file ignored"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := client.OperatorTokenPath(dir)
			if tt.contents != nil {
				if err := os.WriteFile(path, []byte(*tt.contents), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			removeOperatorToken(dir, "mine")
			_, err := os.Lstat(path)
			if tt.wantKept {
				if err != nil {
					t.Fatalf("token file = %v, want it kept", err)
				}
				return
			}
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("token file = %v, want it absent", err)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

type handlerTestTransport struct {
	handler http.Handler
}

func (transport handlerTestTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Body != nil {
		defer request.Body.Close()
	}
	response := httptest.NewRecorder()
	transport.handler.ServeHTTP(response, request)
	return response.Result(), nil
}

func TestDaemonFakeSmokeThroughHandler(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	repo, state := gitRepo(t), t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", repo}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	runGit("config", "user.name", "Smoke Test")
	runGit("config", "user.email", "smoke@example.test")
	runGit("commit", "--allow-empty", "--no-gpg-sign", "-qm", "Initial fixture")
	deps := daemonDeps(state)
	db, err := deps.OpenStore(filepath.Join(state, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	var app *hub.Hub
	factory := deps.NewBrokerForHub(func() *hub.Hub { return app })
	app = hub.New(hub.Deps{Store: db, StateDir: state, Workspace: deps.Workspace, NewAgent: deps.NewAgent, Specs: deps.Specs, BrokerFactory: factory})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("hub run: %v", err)
		}
	})
	select {
	case <-app.Ready():
	case <-time.After(5 * time.Second):
		t.Fatal("hub readiness timed out")
	}

	operatorToken, err := writeOperatorToken(state)
	if err != nil {
		t.Fatal(err)
	}
	d := &daemonTestClient{
		Client: &http.Client{Transport: handlerTestTransport{handler: api.NewHandler(app, db, operatorToken)}, Timeout: 5 * time.Second},
		state:  state, repo: repo, check: []string{"/bin/sh", "-c", "echo smoke passed > smoke-result.txt"},
	}
	cfg := bytes.Replace(d.manifest(t, "demo", "Implement the smoke request."),
		[]byte(`"adapter":"fake"`), []byte(`"adapter":"fake","models":["quota-1h","ok"]`), 1)
	d.call(t, http.MethodPost, "/config",
		client.PublishConfigRequest{Expected: "none", Confirm: true, Config: cfg}, http.StatusOK, nil)
	task := d.submit(t, "smoke-1", "Run the smoke test.")
	d.awaitTask(t, task.ID, client.TaskAwaitingApproval)
	events, err := db.Events(ctx, task.ID, tasks.ModelSelected, tasks.ModelFallback)
	if err != nil || len(events) != 2 || events[0].Kind != tasks.ModelSelected || events[1].Kind != tasks.ModelFallback {
		t.Fatalf("model events = %+v, %v", events, err)
	}
	if again := d.submit(t, "smoke-1", "Run the smoke test."); again.ID != task.ID {
		t.Fatalf("idempotent submission returned %s, want %s", again.ID, task.ID)
	}
	approval := d.pendingApproval(t, task.ID)
	d.call(t, http.MethodPost, "/approvals/"+approval.ID, client.DecisionRequest{Decision: client.DecisionApprove, Hash: approval.Hash}, http.StatusOK, nil)
	delivered := d.awaitTask(t, task.ID, client.TaskSucceeded)
	if delivered.Delivery == nil || delivered.Delivery.Branch != "goworker/"+task.ID {
		t.Fatalf("delivery = %+v", delivered.Delivery)
	}
	if got := runGit("show", delivered.Delivery.Branch+":smoke-result.txt"); got != "smoke passed\n" {
		t.Fatalf("delivered file = %q", got)
	}
	awaitRemoval(t, filepath.Join(state, "workspaces", task.ID))
}

func TestLockFailure(t *testing.T) {
	other := errors.New("input/output error")
	tests := []struct {
		name string
		err  error
		want string
		is   error
	}{
		{"held by a daemon", syscall.EWOULDBLOCK,
			"a daemon already runs for the state directory /state: goworker status shows it and goworker stop ends it", nil},
		{"other cause", other, "lock the state directory: input/output error", other},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := lockFailure("/state", tt.err)
			if err.Error() != tt.want {
				t.Errorf("error = %q, want %q", err, tt.want)
			}
			if tt.is != nil && !errors.Is(err, tt.is) {
				t.Errorf("error %v does not wrap %v", err, tt.is)
			}
		})
	}
}

func TestLockStateDirRefusals(t *testing.T) {
	open, link := filepath.Join(t.TempDir(), "open"), filepath.Join(t.TempDir(), "link")
	// Chmod, since the umask may take permissions away from Mkdir.
	if err := errors.Join(os.Mkdir(open, 0o700), os.Chmod(open, 0o755), os.Symlink(t.TempDir(), link)); err != nil { //nolint:gosec // The open directory is the case under test.
		t.Fatal(err)
	}
	for _, tt := range []struct{ name, dir, want string }{
		{"open to others", open, "other users can open the state directory: run chmod 700 " + strconv.Quote(open)},
		{"a link", link, "the state directory " + link + " is not a directory"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, _, err := lockStateDir(tt.dir); err == nil || err.Error() != tt.want {
				t.Errorf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

// A daemon that starts right after another one was killed finds the lock held
// for a moment by a process that the killed one was starting.
func TestLockStateDirWaitsForAKilledDaemon(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	if err := os.Chmod(state, 0o700); err != nil {
		t.Fatal(err)
	}
	_, held, err := lockStateDir(state)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(100*time.Millisecond, func() { _ = held.Close() })
	_, lock, err := lockStateDir(state)
	if err != nil {
		t.Fatal(err)
	}
	_ = lock.Close()
}

func TestListenControlSocketExplainsALongPath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), strings.Repeat("d", maxSocketPath))
	_, err := listenControlSocket(filepath.Join(dir, "hub.sock"))
	if err == nil || !strings.Contains(err.Error(), "shorter state directory") {
		t.Fatalf("error = %v, want advice to use a shorter state directory", err)
	}
}

func TestEmptyStateDirIsRefused(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, args := range [][]string{{"--state-dir", "", "stop"}, {"--state-dir=", "status"}} {
		err := run(t.Context(), args)
		if cli.ExitStatus(err) != 2 || !strings.Contains(cli.ErrorText(err), "--state-dir needs a directory") {
			t.Errorf("run(%q) = %v, want a usage error", args, err)
		}
	}
}
