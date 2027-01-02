package antigravity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const (
	bubblewrap = "/usr/bin/bwrap"
	linuxCache = "/tmp/go-build"
	linuxState = "/data/state"
)

// errProcMount means that the host does not let Bubblewrap mount a new /proc.
var errProcMount = errors.New("cannot mount a new /proc")

// linuxArgv returns the agy command inside a sandbox that passed its probe.
// Only a host that refuses to mount a new /proc gets the fixed link instead.
func linuxArgv(ctx context.Context, bwrap string, s agents.Step, workspace, home, exe string) ([]string, error) {
	cli, err := cliArgs(s, exe)
	if err != nil {
		return nil, err
	}
	sandbox, err := probedLinuxSandbox(ctx, bwrap, s, workspace, home, exe, true)
	if errors.Is(err, errProcMount) {
		sandbox, err = probedLinuxSandbox(ctx, bwrap, s, workspace, home, exe, false)
	}
	if err != nil {
		return nil, err
	}
	return append(sandbox, cli...), nil
}

func probedLinuxSandbox(ctx context.Context, bwrap string, s agents.Step, workspace, home, exe string, newProc bool) ([]string, error) {
	mounts, err := linuxSandbox(s, workspace, home, exe, newProc)
	if err != nil {
		return nil, err
	}
	sandbox := append([]string{bwrap}, mounts...)
	if err := probeLinuxSandbox(ctx, sandbox, s, workspace, exe, newProc); err != nil {
		return nil, err
	}
	return sandbox, nil
}

func overlaps(path, root string) bool { return inside(path, root) || inside(root, path) }

// linuxSandbox returns the Bubblewrap arguments up to the command to run.
func linuxSandbox(s agents.Step, workspace, home, exe string, newProc bool) ([]string, error) {
	args := []string{"--unshare-user", "--unshare-pid", "--unshare-ipc", "--die-with-parent",
		"--new-session", "--tmpfs", "/tmp", "--dir", home, "--setenv", "HOME", home}
	// agy reads /proc/self/exe before each command. Never bind the host /proc:
	// its magic links reach processes outside the PID namespace.
	if newProc {
		args = append(args, "--proc", "/proc")
	} else {
		args = append(args, "--symlink", exe, "/proc/self/exe")
	}
	if s.Access == workflows.AccessEditAndRun {
		args = append(args, "--dev", "/dev")
	} else {
		for _, device := range []string{"/dev/null", "/dev/zero", "/dev/random", "/dev/urandom"} {
			args = append(args, "--dev-bind", device, device)
		}
	}

	system := []string{"/usr", "/etc", "/bin", "/sbin", "/lib", "/lib64", "/lib32", "/libx32"}
	for _, root := range system {
		for _, path := range []string{home, workspace} {
			if overlaps(path, root) {
				return nil, fmt.Errorf("antigravity: sandbox path %q overlaps system mount %q", path, root)
			}
		}
		if err := checkLinuxMount(root, s.DenyRead); err != nil {
			return nil, err
		}
		args = append(args, "--ro-bind-try", root, root)
	}
	// Some Linux installations point resolv.conf into /run. Expose only its
	// target file so DNS works without mounting the host runtime directory.
	if resolver, err := resolve("/etc/resolv.conf"); err == nil && inside(resolver, "/run") {
		if err := checkLinuxMount(resolver, s.DenyRead); err != nil {
			return nil, err
		}
		args = append(args, "--ro-bind", resolver, resolver)
	}
	for _, path := range []string{home, workspace, exe} {
		for _, root := range []string{"/proc", "/dev", "/sys", linuxCache} {
			if overlaps(path, root) {
				return nil, fmt.Errorf("antigravity: sandbox path %q overlaps reserved path %q", path, root)
			}
		}
	}
	if inside(home, workspace) || inside(exe, workspace) || inside("/tmp", workspace) || inside(linuxState, workspace) || overlaps(home, linuxState) || inside(exe, linuxState) {
		return nil, errors.New("antigravity: sandbox workspace, home or executable overlaps a protected directory")
	}
	if err := checkLinuxMount(exe, s.DenyRead); err != nil {
		return nil, err
	}
	gemini := filepath.Join(home, ".gemini")
	session := filepath.Join(gemini, "antigravity-cli")
	if overlaps(workspace, gemini) || inside(exe, gemini) {
		return nil, errors.New("antigravity: sandbox workspace or executable overlaps Gemini session files")
	}
	for _, path := range []string{gemini, session} {
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("antigravity: inspect Gemini directory: %w", err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("antigravity: %q must be a real directory", path)
		}
		if err := checkLinuxMount(path, s.DenyRead); err != nil {
			return nil, err
		}
		mode := "--ro-bind"
		if path == session {
			mode = "--bind"
		}
		args = append(args, mode, path, path)
	}

	// Mount only the project cache, at an address inside the private /tmp.
	if s.BuildCache != "" {
		cache, err := resolve(s.BuildCache)
		if err != nil {
			return nil, fmt.Errorf("antigravity: resolve Go build cache: %w", err)
		}
		if err := process.CheckDir(cache); err != nil {
			return nil, fmt.Errorf("antigravity: check Go build cache: %w", err)
		}
		for _, root := range append(system, "/proc", "/dev", "/sys") {
			if overlaps(cache, root) {
				return nil, fmt.Errorf("antigravity: sandbox cache overlaps system path %q", root)
			}
		}
		if inside(home, cache) ||
			overlaps(cache, linuxState) && !inside(filepath.Dir(cache), filepath.Join(linuxState, "build-cache")) {
			return nil, errors.New("antigravity: sandbox cache overlaps a protected directory")
		}
		if err := checkLinuxMount(cache, s.DenyRead); err != nil {
			return nil, err
		}
		args = append(args, "--bind", cache, linuxCache)
	}

	mode := "--ro-bind"
	if s.Access == workflows.AccessEdit || s.Access == workflows.AccessEditAndRun {
		mode = "--bind"
	}
	for _, denied := range s.DenyRead {
		if !overlaps(workspace, denied) {
			continue
		}
		allowed := false
		for _, path := range s.AllowRead {
			if inside(workspace, path) && !inside(denied, path) {
				allowed = true
				break
			}
		}
		if !allowed {
			return nil, fmt.Errorf("antigravity: workspace overlaps private daemon path %q", denied)
		}
	}
	// Do not import the rest of an installation directory outside the system mounts.
	return append(args, mode, workspace, workspace, "--ro-bind", exe, exe, "--chdir", workspace, "--"), nil
}

func checkLinuxMount(path string, denied []string) error {
	for _, private := range denied {
		if overlaps(path, private) {
			return fmt.Errorf("antigravity: sandbox mount %q overlaps private daemon path %q", path, private)
		}
	}
	return nil
}

// probeLinuxSandbox checks the mounts from inside the sandbox. Its script uses
// only what sh has built in, because with the fixed link some systems refuse to
// run their basic commands. It returns errProcMount when Bubblewrap cannot
// mount a new /proc.
func probeLinuxSandbox(ctx context.Context, sandbox []string, s agents.Step, workspace, exe string, newProc bool) error {
	writable := "no"
	if s.Access == workflows.AccessEdit || s.Access == workflows.AccessEditAndRun {
		writable = "yes"
	}
	procMode := "link"
	if newProc {
		procMode = "new"
	}
	const probe = `
[ -d /etc ] && [ ! -w /etc ] || { echo '/etc is missing or writable' >&2; exit 1; }
if [ "$3" = new ]; then
    # Only the init process of Bubblewrap and this shell run in here.
    [ /proc/self -ef "/proc/$$" ] || { echo 'outside /proc is visible' >&2; exit 1; }
    for entry in /proc/[0-9]*; do
        case "$entry" in
            /proc/1|"/proc/$$") ;;
            *) echo "outside process is visible: $entry" >&2; exit 1 ;;
        esac
    done
else
    [ -L /proc/self/exe ] && [ /proc/self/exe -ef "$4" ] ||
        { echo '/proc/self/exe does not link to the agent' >&2; exit 1; }
    for entry in /proc/* /proc/.[!.]* /proc/..?* /proc/self/* /proc/self/.[!.]* /proc/self/..?*; do
        case "$entry" in /proc/self|/proc/self/exe) continue ;; esac
        if [ -e "$entry" ] || [ -L "$entry" ]; then
            echo "/proc shows more than the link: $entry" >&2
            exit 1
        fi
    done
fi
[ -r "$1" ] || { echo 'workspace is unreadable' >&2; exit 1; }
if [ -w "$1" ]; then actual=yes; else actual=no; fi
[ "$actual" = "$2" ] || { echo 'workspace write permissions do not match the policy' >&2; exit 1; }
workspace=$1
shift 4
for private do
    case "$workspace" in
        "${private%/}/"*)
            # Bubblewrap creates the ancestors needed to reach the workspace.
            # Each must contain only the next component of that mount path.
            child=$workspace
            while [ "$child" != "$private" ]; do
                parent=${child%/*}
                parent=${parent:-/}
                [ -r "$parent" ] && [ -x "$parent" ] ||
                    { echo "cannot inspect workspace mount ancestor: $parent" >&2; exit 1; }
                for entry in "${parent%/}"/* "${parent%/}"/.[!.]* "${parent%/}"/..?*; do
                    [ "$entry" = "$child" ] && continue
                    if [ -e "$entry" ] || [ -L "$entry" ]; then
                        echo "private daemon path is visible: $entry" >&2
                        exit 1
                    fi
                done
                child=$parent
            done
            ;;
        *)
            [ ! -e "$private" ] && [ ! -L "$private" ] ||
                { echo "private daemon path is visible: $private" >&2; exit 1; }
            ;;
    esac
done
`
	command := append(slices.Clone(sandbox), "/bin/sh", "-c", probe, "antigravity-probe", workspace, writable, procMode, exe)
	for _, path := range s.DenyRead {
		if !inside(workspace, path) {
			command = append(command, filepath.Clean(path))
		}
	}
	capture := process.NewCapture(nil, nil)
	outcome, err := process.Run(ctx, process.Spec{
		Argv:    command,
		Timeout: 5 * time.Second, Stdout: capture.Stdout(), Stderr: capture.Stderr(),
	})
	_, stderr := capture.Finish(outcome.Status(), nil)
	if err == nil {
		err = agents.FromProcess(outcome.Err())
	}
	if err != nil {
		return fmt.Errorf("antigravity: sandbox probe failed (ensure %s is installed and user namespaces work for the daemon user): %w %s", bubblewrap, err, strings.TrimSpace(stderr))
	}
	if outcome.ExitCode() != 0 {
		if newProc && strings.HasPrefix(stderr, "bwrap: Can't mount proc on ") {
			return fmt.Errorf("antigravity: %w: %s", errProcMount, strings.TrimSpace(stderr))
		}
		return fmt.Errorf("antigravity: sandbox probe failed (verify bubblewrap and user namespaces from the daemon environment): %s: %s", outcome.Status(), strings.TrimSpace(stderr))
	}
	return nil
}
