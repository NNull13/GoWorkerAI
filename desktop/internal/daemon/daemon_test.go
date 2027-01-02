//go:build unix

package daemon

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

var (
	fakeOnce sync.Once
	fakeBin  string
	errFake  error
)

// fakeGoworker builds the stand-in daemon once per test run.
func fakeGoworker(t *testing.T) string {
	t.Helper()
	t.Setenv("SHELL", "") // never run the developer's own shell startup files
	const source = "../../testdata/fakegoworker"
	// Only files this process reads invalidate a cached pass, not those the
	// go build subprocess reads.
	if _, err := os.ReadDir(source); err != nil {
		t.Fatal(err)
	}
	fakeOnce.Do(func() {
		dir, err := os.MkdirTemp("", "gwfake")
		if err != nil {
			errFake = err
			return
		}
		fakeBin = filepath.Join(dir, "goworker")
		out, err := exec.Command("go", "build", "-o", fakeBin, source).CombinedOutput()
		if err != nil {
			errFake = &buildError{err, string(out)}
		}
	})
	if errFake != nil {
		t.Fatal(errFake)
	}
	return fakeBin
}

type buildError struct {
	err error
	out string
}

func (e *buildError) Error() string { return "build fake daemon: " + e.err.Error() + "\n" + e.out }

// shortDir returns a short temp directory so Unix socket paths stay under the OS limit.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "gw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// stubDaemon serves handler on a Unix socket and returns the state directory.
func stubDaemon(t *testing.T, handler http.Handler) string {
	t.Helper()
	dir := shortDir(t)
	ln, err := net.Listen("unix", client.SocketPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(handler)
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	return dir
}

// killFake stops the fake daemon a test started.
func killFake(t *testing.T, stateDir string) {
	t.Helper()
	t.Cleanup(func() {
		raw, err := os.ReadFile(filepath.Join(stateDir, "fake.pid"))
		if err != nil {
			return
		}
		if pid, err := strconv.Atoi(string(raw)); err == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, data, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureStartsTheDaemonNextToTheApp(t *testing.T) {
	state := shortDir(t)
	exeDir := t.TempDir()
	copyFile(t, fakeGoworker(t), filepath.Join(exeDir, "goworker"))
	t.Setenv("PATH", "") // only the app directory may supply the binary
	killFake(t, state)

	l := Launcher{stateDir: state, exeDir: exeDir, wait: 5 * time.Second}
	if err := l.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	args, err := os.ReadFile(filepath.Join(state, "fake.args"))
	if err != nil || string(args) != "--state-dir "+state+" serve" {
		t.Fatalf("daemon args = %q, %v", args, err)
	}
	info, err := os.Stat(filepath.Join(state, "logs", "daemon.log"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("daemon.log = %v, %v", info, err)
	}
	dirInfo, err := os.Stat(filepath.Join(state, "logs"))
	if err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("logs dir = %v, %v", dirInfo, err)
	}
	if err := l.Ensure(t.Context()); err != nil {
		t.Fatalf("second ensure with a running daemon: %v", err)
	}
}

// The image of an AppImage goes away when the window closes, and the daemon goes on.
func TestEnsureKeepsTheDaemonOfAnAppImage(t *testing.T) {
	state := shortDir(t)
	image := t.TempDir()
	copyFile(t, fakeGoworker(t), filepath.Join(image, "goworker"))
	// The copy of an earlier version is replaced.
	if err := os.Mkdir(filepath.Join(state, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "bin", "goworker"), []byte("old"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "")
	t.Setenv("APPDIR", image)
	killFake(t, state)

	l := Launcher{stateDir: state, exeDir: image, wait: 5 * time.Second}
	if err := l.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join(image, "goworker"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(state, "bin", "goworker"))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("the daemon was not kept: %d bytes, %v; want %d", len(got), err, len(want))
	}
	if files, err := os.ReadDir(filepath.Join(state, "bin")); err != nil || len(files) != 1 {
		t.Fatalf("files left in bin: %v, %v", files, err)
	}
}

func TestInstall(t *testing.T) {
	program := func(t *testing.T, dir string) string {
		t.Helper()
		path := filepath.Join(dir, "goworker")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	t.Setenv("PATH", t.TempDir())
	state, app := t.TempDir(), t.TempDir()
	launcher := Launcher{stateDir: state, exeDir: app}
	check := func(name, want string) {
		t.Helper()
		if got := launcher.Install(); got.Program != want || got.StateDir != state {
			t.Errorf("%s: %+v, want the program %q", name, got, want)
		}
	}
	check("no program", "")
	beside := program(t, app)
	check("next to the app", beside)
	t.Setenv("APPDIR", app)
	check("inside an image, with no copy yet", "")
	check("inside an image, with its copy", program(t, filepath.Join(state, "bin")))
}

func TestPassing(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, path, appDir string
		want               bool
	}{
		{"installed", "/usr/bin/goworker", "", false},
		{"in Applications", "/Applications/GoWorkerAI.app/Contents/MacOS/goworker", "", false},
		{"in the image", "/tmp/.mount_a/usr/bin/goworker", "/tmp/.mount_a", true},
		{"another program is an AppImage", "/usr/bin/goworker", "/tmp/.mount_a", false},
		{"similar name", "/tmp/.mount_ab/goworker", "/tmp/.mount_a", false},
		{"on the disk image", "/Volumes/GoWorkerAI/GoWorkerAI.app/Contents/MacOS/goworker", "", true},
		{"not moved from Downloads", "/private/var/folders/x/T/AppTranslocation/1/d/GoWorkerAI.app/Contents/MacOS/goworker", "", true},
	} {
		if got := passing(tt.path, tt.appDir); got != tt.want {
			t.Errorf("%s: passing = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestWithoutImage(t *testing.T) {
	t.Parallel()
	env := []string{"HOME=/home/ana", "APPDIR=/m", "APPIMAGE=/a.AppImage", "ARGV0=a", "OWD=/", "XDG_DATA_DIRS=/m/usr/share:/usr/share", "GSETTINGS_SCHEMA_DIR=/m/usr/share/glib-2.0/schemas", "COLORS=a::b"}
	if got, want := withoutImage(env, "/m"), []string{"HOME=/home/ana", "XDG_DATA_DIRS=/usr/share", "COLORS=a::b"}; !slices.Equal(got, want) {
		t.Errorf("withoutImage = %q, want %q", got, want)
	}
	if got := withoutImage(env, ""); !slices.Equal(got, env) {
		t.Errorf("without an image = %q, want it unchanged", got)
	}
}

func TestDaemonPath(t *testing.T) {
	t.Setenv("SHELL", "")
	t.Setenv("HOME", "/home/ana")
	for path, want := range map[string]string{
		"/usr/bin::/bin":                "/usr/bin:/bin:/home/ana/.local/bin",
		"/home/ana/.local/bin:/usr/bin": "/home/ana/.local/bin:/usr/bin",
		"":                              "/home/ana/.local/bin",
	} {
		t.Setenv("PATH", path)
		if got := daemonPath(); got != want {
			t.Errorf("daemonPath with %q = %q, want %q", path, got, want)
		}
	}
}

func TestEnsureFindsTheDaemonOnPath(t *testing.T) {
	state := shortDir(t)
	binDir := t.TempDir()
	copyFile(t, fakeGoworker(t), filepath.Join(binDir, "goworker"))
	t.Setenv("PATH", binDir)
	killFake(t, state)

	l := Launcher{stateDir: state, exeDir: t.TempDir(), wait: 5 * time.Second}
	if err := l.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureSkipsStartingWhenReachable(t *testing.T) {
	state := stubDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("[]"))
	}))
	t.Setenv("PATH", "")
	l := Launcher{stateDir: state, exeDir: t.TempDir(), wait: time.Second}
	if err := l.Ensure(t.Context()); err != nil {
		t.Fatalf("a reachable daemon needs no binary: %v", err)
	}
}

func TestEnsureReportsAMissingBinary(t *testing.T) {
	t.Setenv("PATH", "")
	l := Launcher{stateDir: shortDir(t), exeDir: t.TempDir(), wait: time.Second}
	err := l.Ensure(t.Context())
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("ensure error = %v", err)
	}
	want := Outage{Code: "DAEMON_NOT_FOUND", Message: err.Error(), Command: "goworker --state-dir " + l.stateDir + " serve"}
	if got := l.Outage(err); got != want {
		t.Fatalf("outage = %+v, want %+v", got, want)
	}
}

func TestEnsureTimesOutWhenTheDaemonNeverAnswers(t *testing.T) {
	state := shortDir(t)
	exeDir := t.TempDir()
	scriptBody := "#!/bin/sh\nexit 0\n"
	if err := os.WriteFile(filepath.Join(exeDir, "goworker"), []byte(scriptBody), 0o755); err != nil {
		t.Fatal(err)
	}
	l := Launcher{stateDir: state, exeDir: exeDir, wait: 400 * time.Millisecond}
	err := l.Ensure(t.Context())
	if err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Fatalf("ensure error = %v", err)
	}
}

// A window that points at a forwarded socket must not start a local daemon
// when the tunnel is down.
func TestEnsureLeavesARemoteDirectoryAlone(t *testing.T) {
	tests := []struct {
		name       string
		files      []string
		wantRemote bool
	}{
		{"token copy without the tunnel", []string{"operator.token"}, true},
		{"socket the tunnel left behind", []string{"hub.sock"}, true},
		{"both", []string{"operator.token", "hub.sock"}, true},
		{"local daemon that crashed", []string{"operator.token", "hub.sock", "state.sqlite"}, false},
		{"local daemon that stopped", []string{"state.sqlite"}, false},
		{"first use", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			state, exeDir := shortDir(t), t.TempDir()
			for _, name := range tt.files {
				if err := os.WriteFile(filepath.Join(state, name), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			const script = "#!/bin/sh\ntouch \"$2/started\"\n"
			if err := os.WriteFile(filepath.Join(exeDir, "goworker"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			l := Launcher{stateDir: state, exeDir: exeDir, wait: time.Second}
			err := l.Ensure(t.Context())
			if errors.Is(err, errRemote) != tt.wantRemote || l.Remote() != tt.wantRemote {
				t.Fatalf("ensure error = %v, remote %v; want remote %v", err, l.Remote(), tt.wantRemote)
			}
			started := func() bool {
				_, statErr := os.Stat(filepath.Join(state, "started"))
				return statErr == nil
			}
			// A loaded machine may run the script after Ensure gave up on it.
			for deadline := time.Now().Add(10 * time.Second); !tt.wantRemote && !started() && time.Now().Before(deadline); {
				time.Sleep(10 * time.Millisecond)
			}
			if started() == tt.wantRemote {
				t.Fatalf("daemon started: %v, want %v", !tt.wantRemote, tt.wantRemote)
			}
			if _, statErr := os.Stat(filepath.Join(state, "logs")); tt.wantRemote && statErr == nil {
				t.Fatal("the remote directory was changed")
			}
			want := "DAEMON_START_FAILED"
			if tt.wantRemote {
				want = "DAEMON_REMOTE"
			}
			got := l.Outage(err)
			if got.Code != want || (got.Command == "") != tt.wantRemote || (got.Log == "") != tt.wantRemote {
				t.Fatalf("outage = %+v, want code %s", got, want)
			}
		})
	}
}

func TestEnsureHonorsCancellation(t *testing.T) {
	exeDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(exeDir, "goworker"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	l := Launcher{stateDir: shortDir(t), exeDir: exeDir, wait: 5 * time.Second}
	if err := l.Ensure(ctx); err == nil {
		t.Fatal("cancelled ensure succeeded")
	}
}

func TestReachableTreatsAPIErrorsAsUp(t *testing.T) {
	dir := stubDaemon(t, nil)
	daemonClient := client.New(client.SocketPath(dir))
	// A nil handler serves 404, which the client reports as an HTTP error, not a transport failure.
	if !reachable(t.Context(), daemonClient) {
		t.Fatal("a daemon that answers with an error should count as reachable")
	}
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"/plain/dir": "/plain/dir",
		"/a b/c":     "'/a b/c'",
		"/a\rb/c":    "'/a\rb/c'",
		"it's":       `'it'\''s'`,
		"":           "''",
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLoginPath(t *testing.T) {
	tests := []struct {
		name    string
		shell   string // body of a fake shell; empty for no shell
		timeout time.Duration
		want    string
	}{
		{"reads the PATH", `PATH=/tools/bin:/usr/bin; shift 3; eval "$1"`, time.Minute, "/tools/bin:/usr/bin"},
		{"ignores startup output", `echo welcome; printf 'no newline'; PATH=/tools/bin; shift 3; eval "$1"`, time.Minute, "/tools/bin"},
		{"shell fails", `exit 1`, time.Minute, ""},
		{"shell prints nothing useful", `echo hello`, time.Minute, ""},
		{"shell hangs", `sleep 600`, 50 * time.Millisecond, ""},
		{"no shell", "", time.Minute, ""},
	}
	// The cases run one after the other: a fake shell written while a parallel
	// case forks can still be open for writing in that child, and executing it
	// then fails with "text file busy".
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			shell := ""
			if tt.shell != "" {
				shell = filepath.Join(t.TempDir(), "shell")
				if err := os.WriteFile(shell, []byte("#!/bin/sh\n"+tt.shell+"\n"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if got := loginPath(shell, tt.timeout); got != tt.want {
				t.Errorf("loginPath = %q, want %q", got, tt.want)
			}
		})
	}
}
