package antigravity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestLinuxSandboxRejectsPrivateMounts(t *testing.T) {
	home := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(home, ".gemini")); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, workspace, home, exe, want string
		step                             agents.Step
	}{
		{name: "linked session root", workspace: "/work/task", home: home, exe: "/usr/bin/agy", want: "must be a real directory"},
		{name: "state root as workspace", workspace: linuxState, home: "/home/agy", exe: "/usr/bin/agy", want: "protected directory"},
		{name: "private executable", workspace: "/work/task", home: "/home/agy", exe: linuxState + "/agy", want: "protected directory"},
		{name: "workspace over denied child", workspace: "/work/task", home: "/home/agy", exe: "/usr/bin/agy", want: "private daemon path", step: agents.Step{DenyRead: []string{"/work/task/private"}, AllowRead: []string{"/work/task"}}},
		{name: "system mount over daemon state", workspace: "/work/task", home: "/home/agy", exe: "/usr/bin/agy", want: "private daemon path", step: agents.Step{DenyRead: []string{"/etc/state/private"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := linuxSandbox(tt.step, tt.workspace, tt.home, tt.exe, true)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("got %v, want %q", err, tt.want)
			}
		})
	}
}

func TestLinuxWorkspaceMounts(t *testing.T) {
	const workspace = "/work/task"
	for _, tt := range []struct {
		access, mode string
	}{
		{access: "", mode: "--ro-bind"},
		{access: workflows.AccessReadOnly, mode: "--ro-bind"},
		{access: workflows.AccessEdit, mode: "--bind"},
		{access: workflows.AccessEditAndRun, mode: "--bind"},
	} {
		t.Run(tt.access, func(t *testing.T) {
			args, err := linuxSandbox(agents.Step{Access: tt.access}, workspace, "/home/agy", "/usr/local/bin/agy", true)
			if err != nil {
				t.Fatal(err)
			}
			mount := slices.Index(args, workspace)
			if mount < 1 || args[mount-1] != tt.mode || args[mount+1] != workspace {
				t.Fatalf("expected %s for workspace, got %q", tt.mode, args)
			}
			if slices.Contains(args, "--unshare-net") {
				t.Fatalf("unexpected network isolation: %q", args)
			}
		})
	}
}

// TestLinuxArgvChoosesProc runs the probe against a stand-in for Bubblewrap,
// so both kinds of host are covered wherever the tests run.
func TestLinuxArgvChoosesProc(t *testing.T) {
	const (
		exe     = "/usr/local/bin/agy"
		refused = "bwrap: Can't mount proc on /proc: Operation not permitted"
	)
	newProc := []string{"--proc", "/proc"}
	fixedLink := []string{"--symlink", exe, "/proc/self/exe"}
	for _, tt := range []struct {
		name, onNew, onLink string
		want                []string
		wantErr             string
	}{
		{name: "host mounts a new proc", onLink: "unexpected fixed link", want: newProc},
		{name: "container refuses a new proc", onNew: refused, want: fixedLink},
		{name: "another mount fails", onNew: "bwrap: Can't mount tmpfs on /tmp: Operation not permitted", wantErr: "Can't mount tmpfs"},
		{name: "namespaces are blocked", onNew: "bwrap: No permissions to create a new namespace", wantErr: "No permissions"},
		{name: "probe rejects the new proc", onNew: "outside process is visible: /proc/7", wantErr: "outside process"},
		{name: "fixed link fails too", onNew: refused, onLink: "/proc shows more than the link", wantErr: "more than the link"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bwrap := filepath.Join(t.TempDir(), "bwrap")
			const script = `#!/bin/sh
message='%s'
for arg do [ "$arg" != --proc ] || message='%s'; done
[ -z "$message" ] || { echo "$message" >&2; exit 1; }
`
			quote := strings.NewReplacer("'", `'\''`)
			body := fmt.Sprintf(script, quote.Replace(tt.onLink), quote.Replace(tt.onNew))
			if err := os.WriteFile(bwrap, []byte(body), 0o700); err != nil {
				t.Fatal(err)
			}
			step := agents.Step{Access: workflows.AccessReadOnly, Network: true, Prompt: "test"}
			args, err := linuxArgv(t.Context(), bwrap, step, "/work/task", "/home/agy", exe)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("got %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, mount := range [][]string{newProc, fixedLink} {
				wanted := slices.Equal(mount, tt.want)
				if at := slices.Index(args, mount[0]); (at >= 0) != wanted || wanted && !slices.Equal(args[at:at+len(mount)], mount) {
					t.Fatalf("got %q, want only %q for /proc", args, tt.want)
				}
			}
		})
	}
}

// TestLinuxSandboxProbeRejectsHostProc runs the probe with no sandbox, where
// the /proc of the host is visible.
func TestLinuxSandboxProbeRejectsHostProc(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux")
	}
	for _, tt := range []struct {
		name    string
		newProc bool
		want    string
	}{
		{name: "new proc", newProc: true, want: "outside"},
		{name: "fixed link", want: "does not link to the agent"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// The probe wants a read-only /etc before it looks at /proc.
			if os.Geteuid() == 0 {
				t.Skip("root can write /etc")
			}
			step := agents.Step{Access: workflows.AccessReadOnly}
			err := probeLinuxSandbox(t.Context(), []string{"/usr/bin/env"}, step, "/usr", "/usr/bin/true", tt.newProc)
			if err == nil || !strings.Contains(err.Error(), tt.want) || errors.Is(err, errProcMount) {
				t.Fatalf("got %v, want %q", err, tt.want)
			}
		})
	}
}

func TestLinuxSandboxProbeRejectsFailedCommand(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err := probeLinuxSandbox(ctx, []string{"/bin/sh", "-c", "echo sandbox-error >&2; exit 1"}, agents.Step{}, "/work/task", "/usr/bin/agy", true)
	if err == nil || !strings.Contains(err.Error(), "sandbox probe failed") || !strings.Contains(err.Error(), "sandbox-error") {
		t.Fatalf("got %v, want the sandbox probe failure and its diagnostic", err)
	}
}

func TestLinuxSandbox(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux")
	}
	if _, err := os.Stat(bubblewrap); os.IsNotExist(err) {
		t.Skipf("bubblewrap is unavailable at %s", bubblewrap)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bubblewrap, "--unshare-user", "--unshare-pid", "--unshare-ipc", "--die-with-parent",
		"--ro-bind", "/usr", "/usr", "--ro-bind-try", "/lib", "/lib", "--ro-bind-try", "/lib64", "/lib64", "--", "/usr/bin/true")
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		output := string(out)
		if strings.Contains(output, "uid map") || strings.Contains(output, "creating new namespace") ||
			strings.Contains(output, "No permissions to create a new namespace") ||
			strings.Contains(output, "setting up uid namespace") ||
			strings.Contains(output, "/ns/ns failed: No such file or directory") {
			t.Skipf("host blocks bubblewrap namespaces: %v: %s", err, strings.TrimSpace(output))
		}
		t.Fatalf("bubblewrap namespace check: %v: %s", err, output)
	}
	// Resolve the stand-in for agy as Agent.Run does: Bubblewrap rejects a
	// symlink as a mount destination, and some systems link this command.
	exe, err := resolve("/usr/bin/true")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	session := filepath.Join(home, ".gemini", "antigravity-cli")
	state := filepath.Join(dir, "state")
	workspace := filepath.Join(state, "workspaces", "task")
	cache := filepath.Join(state, "build-cache", "project")
	for _, path := range []string{session, workspace, cache} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	homeFile := filepath.Join(home, "private")
	stateFile := filepath.Join(state, "private")
	siblingFile := filepath.Join(filepath.Dir(workspace), ".sibling")
	login := filepath.Join(home, ".gemini", "login")
	for _, path := range []string{homeFile, stateFile, siblingFile, login} {
		if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range map[string]string{
		"home-link":  homeFile,
		"state-link": "../../private",
		"proc-link":  "/proc/1/root" + stateFile,
	} {
		if err := os.Symlink(target, filepath.Join(workspace, name)); err != nil {
			t.Fatal(err)
		}
	}

	for _, policy := range Policies() {
		t.Run(policy.Access, func(t *testing.T) {
			step := agents.Step{
				Access: policy.Access, Network: policy.Network, Prompt: "test",
				DenyRead: []string{stateFile, filepath.Dir(workspace)}, AllowRead: []string{workspace},
			}
			if policy.Access == workflows.AccessEditAndRun {
				step.BuildCache = cache
			}
			// Probe and exercise exactly the mounts used by a normal launch.
			args, err := linuxArgv(t.Context(), bubblewrap, step, workspace, home, exe)
			if err != nil {
				t.Fatal(err)
			}
			newProc := slices.Contains(args, "--proc")
			t.Logf("new /proc: %t", newProc)
			if newProc {
				// Containers use the fixed link. Check it here too.
				if _, err := probedLinuxSandbox(t.Context(), bubblewrap, step, workspace, home, exe, false); err != nil {
					t.Fatal(err)
				}
			}
			const script = `
set -eu
if [ "$7" = true ]; then
    [ /proc/self -ef "/proc/$$" ]
else
    [ /proc/self/exe -ef "$8" ]
    [ ! -e /proc/1 ]
fi
[ ! -e "/proc/1/root$1" ]
[ "$(cat "$HOME/.gemini/login")" = fixture ]
[ "$(ls "$HOME/.gemini/login")" = "$HOME/.gemini/login" ]
[ ! -e "$1" ]
[ ! -e "$2" ]
[ ! -e "$3" ]
[ ! -e "$4" ]
[ ! -e "$6" ]
for link in home-link state-link proc-link; do
    [ -L "$link" ]
    ! cat "$link" 2>/dev/null || exit 1
done
[ -r "$HOME/.gemini/login" ]
! (echo x > "$HOME/.gemini/login") 2>/dev/null || exit 1
[ ! -w /etc ]
for path in "$1" "$2" home-link state-link proc-link; do
    # A path under the private /tmp may accept a write into its own tmpfs.
    (echo x > "$path") 2>/dev/null || true
done
echo x > "$HOME/.gemini/antigravity-cli/session"
echo x > /tmp/private
if [ "$5" = read_only ]; then
    ! (echo x > workspace-file) 2>/dev/null || exit 1
else
    echo x > workspace-file
fi
if [ "$5" = edit_and_run ]; then
    echo x > /tmp/go-build/entry
else
    [ ! -e /tmp/go-build ]
fi
`
			separator := slices.Index(args, "--")
			args = append(args[:separator+1], "/bin/sh", "-c", script, "test", homeFile, stateFile, cache, filepath.Join(dir, "host-tmp"), policy.Access, siblingFile, strconv.FormatBool(newProc), exe)
			if err := os.WriteFile(filepath.Join(dir, "host-tmp"), []byte("outside"), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, args[0], args[1:]...)
			cmd.WaitDelay = time.Second
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("isolation check failed: %v\n%s", err, out)
			}
			for _, path := range []string{homeFile, stateFile, login} {
				if data, err := os.ReadFile(path); err != nil || string(data) != "fixture" {
					t.Fatalf("host file %s = %q, %v", path, data, err)
				}
			}
			if policy.Access == workflows.AccessEditAndRun {
				if data, err := os.ReadFile(filepath.Join(cache, "entry")); err != nil || string(data) != "x\n" {
					t.Fatalf("cache entry = %q, %v", data, err)
				}
			}
		})
	}
}
