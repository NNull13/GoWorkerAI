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

func linuxArgv(ctx context.Context, s agents.Step, workspace, home, exe string) ([]string, error) {
	cli, err := cliArgs(s, exe)
	if err != nil {
		return nil, err
	}
	sandbox, err := linuxSandbox(s, workspace, home, exe)
	if err != nil {
		return nil, err
	}
	if err := probeLinuxSandbox(ctx, sandbox, workspace, s.Access, s.DenyRead); err != nil {
		return nil, err
	}
	return append(sandbox, cli...), nil
}

func overlaps(path, root string) bool { return inside(path, root) || inside(root, path) }

func linuxSandbox(s agents.Step, workspace, home, exe string) ([]string, error) {
	// A host procfs bind can expose magic links to processes outside the PID
	// namespace. A fresh procfs mount is also unavailable on some daemon hosts.
	args := []string{bubblewrap, "--unshare-user", "--unshare-pid", "--unshare-ipc", "--die-with-parent",
		"--new-session", "--tmpfs", "/tmp", "--dir", home, "--setenv", "HOME", home}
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

func probeLinuxSandbox(ctx context.Context, sandbox []string, workspace, access string, denied []string) error {
	writable := "no"
	if access == workflows.AccessEdit || access == workflows.AccessEditAndRun {
		writable = "yes"
	}
	const probe = `
[ -d /etc ] && [ ! -w /etc ] || { echo '/etc is missing or writable' >&2; exit 1; }
[ ! -e /proc/self ] || { echo '/proc is visible' >&2; exit 1; }
[ -r "$1" ] || { echo 'workspace is unreadable' >&2; exit 1; }
if [ -w "$1" ]; then actual=yes; else actual=no; fi
[ "$actual" = "$2" ] || { echo 'workspace write permissions do not match the policy' >&2; exit 1; }
workspace=$1
shift 2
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
	command := append(slices.Clone(sandbox), "/bin/sh", "-c", probe, "antigravity-probe", workspace, writable)
	for _, path := range denied {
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
		return fmt.Errorf("antigravity: sandbox probe failed (verify bubblewrap and user namespaces from the daemon environment): %s: %s", outcome.Status(), strings.TrimSpace(stderr))
	}
	return nil
}
