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
docker exec goworker goworker config apply /work/my-app/goworker.yaml --expect current
docker exec goworker goworker submit fix-issue --project my-app --input /work/request.json --key first
docker exec goworker goworker approvals list
```

[`compose.yaml`](../compose.yaml) does the same with bind mounts: set `GOWORKER_PROJECTS` to the repository folder, and optionally `GOWORKER_STATE`, `GOWORKER_UID`, and `GOWORKER_GID`, then run `docker compose up -d`.

## Using the host CLI or the desktop app

The daemon listens on the Unix socket `hub.sock` inside the state directory, and only the owner of that directory may use it. With the state directory on a bind mount and the container running as your own user, the host `goworker` CLI and the desktop app can reach the daemon by pointing `GOWORKER_STATE_DIR` at that folder. A named volume keeps the socket inside Docker, so use `docker exec` then.

## Agent CLIs

The base image ships no agent CLI, because each provider has its own install method, sign-in, and terms. To use one, build an image on top of this one that installs the CLI, and mount its sign-in from the host, for example `~/.codex` or `~/.claude` into `/home/goworker`. Keep credentials in mounts, never in the image.

The agents' command sandboxes need kernel features that a default container may not grant: Claude Code's sandbox on Linux uses bubblewrap and user namespaces, and Codex uses Landlock. For `edit_and_run`, the Claude Code adapter makes the step fail when the sandbox cannot start instead of running commands outside it. Check that a step with commands starts before relying on it, and do not widen the container's privileges to make a sandbox start without understanding what that exposes.

## Limits

- The image targets Linux on amd64 and arm64. Windows is not supported.
- The release workflow does not publish the image yet; build it from source.
