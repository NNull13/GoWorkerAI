# Docker

GoWorkerAI runs on Linux in a container: the image holds the `goworker` binary, `git`, and `tini`, and starts `goworker serve`. Use it to try GoWorkerAI on a Linux machine without installing Go, or to keep the daemon in its own environment. The desktop app is not part of the image; build it on the host as described in the [desktop guide](../desktop/README.md).

## What runs in the container

| Part | In the image | Notes |
| --- | --- | --- |
| Daemon and CLI | Yes | `goworker serve` is the default command. Run CLI commands with `docker exec`. |
| Simulated agent (`fake`) | Yes | Needs nothing else. The [fake smoke flow](../README.md#quickstart-fake-smoke) works as written, with paths under `/work`. |
| Codex and Claude Code | No | Build your own image on top of this one with the CLIs installed and signed in. See [Agent CLIs](#agent-clis). |
| Antigravity | No | The adapter requires macOS. |
| Background service | No | Docker restarts the container instead of `goworker service`. |

The image runs as the unprivileged user `goworker` (UID 10001). The state directory is `/home/goworker/state`, kept private (mode 0700) as the daemon requires.

## Build and run

From the repository root:

```sh
docker build -t goworker:local .
docker run -d --name goworker \
  -v goworker-state:/home/goworker/state \
  -v /path/to/repos:/work \
  goworker:local
```

`/path/to/repos` is the folder that holds your Git repositories. Every project path in the manifest must be the path inside the container, such as `/work/my-app`. The daemon writes delivery branches to those repositories and task workspaces read their objects, so the container user must own them; otherwise Git refuses to work in them ("dubious ownership"). Either give the folder to UID 10001, or run the container as your own user with `--user "$(id -u):$(id -g)"` and a state directory that user owns.

Run the CLI inside the container:

```sh
docker exec goworker goworker init --dir /work/my-app
docker exec goworker sed -i 's|^    check: .*|    check: {argv: ["/bin/sh", "-c", "echo ok > smoke-result.txt"], timeout: 10m}|' /work/my-app/goworker.yaml
docker exec goworker goworker config apply /work/my-app/goworker.yaml --expect current
docker exec goworker sh -c 'echo "{\"issue\": \"Smoke test.\"}" > /work/request.json'
docker exec goworker goworker submit fix-issue --project my-app --input /work/request.json --key first
docker exec goworker goworker wait t_0001 --until attention
docker exec goworker goworker approvals list
```

The `sed` line replaces the check that `init` wrote with one that works in the base image. A real check needs the project's tools in the image; without them the task fails at the check. `t_0001` is the ID that `submit` prints.

[`compose.yaml`](../compose.yaml) does the same: set `GOWORKER_PROJECTS` to the repository folder, and optionally `GOWORKER_STATE` (a folder for the state instead of a volume, as `./state` or an absolute path), `GOWORKER_UID`, and `GOWORKER_GID`, then run `docker compose up -d`.

## Using the host CLI or the desktop app

The daemon listens on the Unix socket `hub.sock` inside the state directory, and only the owner of that directory may use it. With the state directory on a bind mount and the container running as your own user, the host `goworker` CLI and the desktop app can reach the daemon by pointing `GOWORKER_STATE_DIR` at that folder. A named volume keeps the socket inside Docker, so use `docker exec` then.

This needs a Linux host. On macOS, Docker runs in a virtual machine whose shared folders may not support Unix sockets: with Colima the daemon stops with `chmod /home/goworker/state/hub.sock: invalid argument`. Keep the state on a named volume there.

## Agent CLIs

The base image ships no agent CLI, because each provider has its own install method, sign-in, and terms. To use one, build an image on top of this one that installs the CLI, and keep its sign-in on a volume, never in the image.

### Agent CLI example

[`examples/docker/claude-code.Dockerfile`](../examples/docker/claude-code.Dockerfile) builds on `goworker:local` and adds Node.js, the Claude Code CLI, and the `bubblewrap` and `socat` packages that its Linux command sandbox uses:

```sh
docker build -t goworker:local .
docker build -f examples/docker/claude-code.Dockerfile -t goworker:claude .
docker run -d --name goworker \
  -v goworker-state:/home/goworker/state \
  -v goworker-claude:/home/goworker/.claude \
  -v /path/to/repos:/work \
  goworker:claude
docker exec -it goworker claude
```

The last command opens Claude Code to sign in once; the sign-in stays on the `goworker-claude` volume. Mounting your own `~/.claude` instead is not a shortcut: on macOS the sign-in is usually in the keychain and not in that folder, and the mount would give the container your personal settings and history. The daemon passes agents a short list of environment variables, so a token in the container's environment does not reach them.

### Commands inside a container

Give agents in a container `access: edit`: they edit files, and the daemon runs the project's check. Do not use `edit_and_run` there. Claude Code's sandbox needs user namespaces, which a default container does not grant (`bwrap: No permissions to create a new namespace`), and the Claude Code adapter then fails the step instead of running commands outside the sandbox. Codex always needs its own sandbox, which was not tried in a container. Do not widen the container's privileges to make a sandbox start without understanding what that exposes.

The check runs in the container too, so the image needs the project's tools, such as Go or Node.js.

## Smoke test

`scripts/docker-smoke.sh [IMAGE]` starts the image (default `goworker:local`) with a throwaway repository and volume, runs a simulated `fix-issue` task through its check, restarts the container while the task waits for approval, then approves it and checks that it succeeds. It needs only Docker on the host. CI runs it on amd64 and arm64.

## Limits

- The image targets Linux on amd64 and arm64. Windows is not supported.
- The release workflow does not publish the image yet; build it from source.
