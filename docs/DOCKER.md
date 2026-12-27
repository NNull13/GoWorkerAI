# Docker

The image holds the daemon, the `goworker` command and Git, for Linux on amd64 and arm64. No image is published. Build it from a checkout.

It has no agent CLI, only the simulated agent. [Agents](#agents) says how to add one. The window runs on the host, not in the image.

## Build and run

```sh
docker build -t goworker:local .
docker run -d --name goworker \
  -v goworker-state:/home/goworker/state \
  -v /path/to/repos:/work \
  goworker:local
```

`/path/to/repos` is the folder with your Git repositories. The container runs as UID 10001. That user must own the repositories, or Git refuses to work there ("dubious ownership"). Give the folder to that user, or run the container as yours, as in [From the host](#from-the-host).

[`compose.yaml`](../compose.yaml) does the same with `docker compose up -d`. Set `GOWORKER_PROJECTS` to the repositories, and optionally `GOWORKER_STATE`, `GOWORKER_UID` and `GOWORKER_GID`.

## Run a task

Use the command inside the container. It finds the daemon without more setup. Every path in a manifest is a path in the container, such as `/work/my-app`:

```sh
docker exec goworker goworker init --dir /work/my-app
docker exec goworker goworker config apply /work/my-app/goworker.yaml
echo '{"issue": "Describe the bug."}' | docker exec -i goworker goworker submit fix-issue --project my-app --input -
docker exec goworker goworker wait TASK --until attention
docker exec -it goworker goworker approve TASK
```

The project check runs in the container too. The image needs the tools of your project, such as Go or Node.js. Without them the task fails at the check.

## Agents

Build an image with the agent CLI on top of this one, and keep its sign-in on a volume, never in the image. For Claude Code there is [an example](../examples/docker/claude-code.Dockerfile):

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

The last command opens Claude Code to sign in once.

- Do not mount your own `~/.claude`. It would give the container your settings and history. On macOS the sign-in is not there.
- A token or API key in the container's environment does not reach the agents. They get only an allowlist of variables.

### Commands inside a container

Give the agents `access: edit`. They edit files, and the daemon runs the check.

`edit_and_run` fails in a default container, and so does every step of Codex, which always uses its sandbox. Both sandboxes create namespaces and mounts inside the container, and the default seccomp filter of Docker refuses that. When Claude Code cannot start any command, the step fails and says why.

To allow it, change two things, and only for a container that you keep for GoWorkerAI:

1. **Seccomp filter.** Copy [Docker's default profile](https://docs.docker.com/engine/security/seccomp/), allow also `clone`, `unshare`, `mount`, `umount2` and `pivot_root`, and start the container with `--security-opt seccomp=FILE`. In Kubernetes, put the file in the seccomp folder of the kubelet on the node and use a `seccompProfile` of type `Localhost`. Keep the rest of the filter: do not use `unconfined`, `--privileged` or `SYS_ADMIN`.
2. **Claude Code only.** Its sandbox also mounts a new `/proc`, which a container refuses with `bwrap: Can't mount proc`. Put this in `/etc/claude-code/managed-settings.json`, in the image or in a read-only mount:

   ```json
   {"sandbox": {"enableWeakerNestedSandbox": true}}
   ```

   In `~/.claude/settings.json` it has no effect, because GoWorkerAI runs Claude Code with `--restricted`, which leaves out the settings of the user.

This has a cost. The new calls give the agents more of the kernel of the host to attack, and with the weaker sandbox a command sees the processes of the container, the daemon among them. The container is then the wall between the agents and the host, so mount in it only what they may reach. It was tried on one arm64 machine with k3s. Another host can refuse it for other reasons, such as AppArmor.

## From the host

On a Linux host, `goworker` and the window can use the daemon in the container. Run it as your user. Keep its state in a private folder of yours. The daemon refuses a state folder that other users can open.

```sh
mkdir -m 700 "$HOME/goworker-state"
export GOWORKER_STATE="$HOME/goworker-state" GOWORKER_PROJECTS=/path/to/repos
export GOWORKER_UID=$(id -u) GOWORKER_GID=$(id -g)
docker compose up -d
GOWORKER_STATE_DIR="$GOWORKER_STATE" goworker status
```

On macOS, the shared folders of the virtual machine may not support Unix sockets. Keep the state on a named volume and use `docker exec`.

## Check the image

`scripts/docker-smoke.sh [IMAGE]` runs a simulated task. It restarts the container while the task waits for approval, approves the task, and checks that it succeeds. CI runs it on amd64 and arm64.
