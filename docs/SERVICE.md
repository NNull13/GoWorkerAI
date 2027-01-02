# Run the daemon on a Linux server

How to keep the daemon running on a machine that nobody looks at. The commands use systemd and the default state directory, `~/.config/goworker` (`$XDG_CONFIG_HOME/goworker` when that is set). For another one, pass `--state-dir DIR` right after `goworker`. To work from your own machine, see [Remote](REMOTE.md).

## Install the service

```sh
curl -fsSL https://github.com/NNull13/GoWorkerAI/releases/latest/download/install.sh | sh
goworker service install
sudo loginctl enable-linger "$USER"
goworker service status
```

- The first line installs `goworker` in `~/.local/bin`. If it says that this is not on your `PATH`, add it before you go on.
- Run `service install` in a terminal where the agent CLIs work, because the service keeps its `PATH`. It returns when the daemon answers. After 30 seconds without an answer it fails and names the log with the reason.
- `enable-linger` lets your services run without a session. Without it, systemd stops the daemon when your last session ends, SSH included, and does not start it at boot.

## After a restart

With linger, the daemon starts at boot. Without it, the daemon starts at your first login. Either way it goes on with its queue, also after a power cut. A task that was running repeats the step it was in, on the changes it had already made. After a crash, systemd starts the daemon again after 5 seconds. `goworker inbox` shows the exceptions. See [When something goes wrong](OPERATING.md#when-something-goes-wrong).

## Disk space

The state directory holds the database, the logs and diffs of each task, and a workspace for each open task: a checkout of the project plus what its checks build. Workspaces take the most and go when the task ends. The daemon prunes step logs and diffs after 30 days or above 5 GiB by default. [Retention](CONFIGURATION.md#retention) changes that, and `goworker storage stats` shows their size.

`build-cache` holds what was compiled with Go for each project: `PROJECT` by its agents and `.checks-PROJECT` by its setup, checks and lint. The daemon keeps each below 2 GiB. It only saves time, so you can delete it when no task runs.

Below 5 GiB of free space on that disk, `goworker inbox`, `status` and `doctor` warn. Below 2 GiB the daemon empties the build caches that nothing uses. If that is not enough, no new task starts. Running tasks finish, and the others start by themselves when there is room.

With a full disk nothing already stored is lost.

- New submissions fail with `database or disk is full`.
- A task that ends stays `running` until there is space.
- A daemon that is starting says that the disk is full and exits. systemd starts it again every 5 seconds.

Free some space and it goes on by itself. You can delete old backups, `state.sqlite.v*.bak`. Never delete `state.sqlite`, or the `-wal` and `-shm` files next to it.

Nothing rotates `logs/daemon.log`. It holds what the daemon prints: startup errors, warnings, and one line for events such as a paused task or an automatic prune. You can empty it while the daemon runs:

```sh
truncate -s 0 ~/.config/goworker/logs/daemon.log
```

## Upgrade

When no task is running, replace the `goworker` binary, for example with the same line that installed it, and install the service again. That restarts the daemon with the new one.

```sh
goworker status
goworker service install
```

A new version upgrades the database when it starts, and first saves the old one as `state.sqlite.v<old>.bak` in the state directory: version 2.0.1 leaves `state.sqlite.v14.bak`. An older binary refuses an upgraded database. To go back:

1. Run `goworker service uninstall`.
2. Move `state.sqlite` and its `-wal` and `-shm` files away, and copy the backup to `state.sqlite`.
3. Put the old binary back and run `goworker service install`.

What happened after the upgrade is lost.

## Back up or move the state

Copy the state directory only while the daemon is stopped. Keep the copy private: it holds everything your tasks read and wrote, and the secrets of your scoped tokens.

```sh
goworker service uninstall
(umask 077; tar -C ~/.config -cpf goworker-state.tar goworker)
```

`uninstall` removes only the service. On the new machine, with the archive and the projects copied:

```sh
mkdir -p ~/.config
tar -C ~/.config -xpf goworker-state.tar
goworker service install
```

- Run the daemon on one copy only.
- Copy the project directories themselves, to the same paths. A `git clone` leaves out the `goworker/` branches and refs that open tasks use. To change the path of a project, first finish or cancel its open tasks, then change `root` in the manifest and publish it.
- Install the agent CLIs there and sign in again: their sign-in is not in the state directory.
- A task that ends after the move can leave a harmless ref under `refs/goworker/`. [Durable task state](STATE.md) says how to delete it.
