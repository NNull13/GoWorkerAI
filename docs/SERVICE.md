# Run the daemon on a Linux server

How to keep the daemon running on a machine that nobody looks at. The commands use systemd and the default state directory, `~/.config/goworker`; for another one, pass `--state-dir DIR` right after `goworker`. To work from your own machine, see [Remote](REMOTE.md).

## Install the service

```sh
goworker service install
sudo loginctl enable-linger "$USER"
goworker service status
```

- Run `install` in a terminal where the agent CLIs work, because the service keeps its `PATH`. It returns when the daemon answers. After 30 seconds without an answer it fails and names the log with the reason.
- `enable-linger` lets your services run without a session. Without it, systemd stops the daemon when your last session ends, SSH included, and does not start it at boot.

## After a restart

The daemon starts at boot and goes on with its queue. Tasks that were queued or waiting for a decision need nothing. A task that was running is `interrupted`: its workspace is kept, and its project waits until you recover it.

```sh
goworker inbox
goworker recover show TASK
goworker recover retry TASK
```

After a crash or a power cut the daemon pauses everything, because an agent may have been left half way. Recover the tasks, then run `goworker resume`.

A crash in the instant a task ends can leave its branch, `goworker/TASK`, although the task is `interrupted`. The retry works on a branch of its own, so you can delete the old one with `git branch -D goworker/TASK`.

## Disk space

The state directory holds the database, the logs and diffs of each task, and a workspace for each open task: a checkout of the project plus what its checks build. Workspaces take the most and go when the task ends. Logs are pruned after 30 days or above 5 GiB by default; [Retention](CONFIGURATION.md#retention) changes that, and `goworker storage stats` shows their size.

With a full disk nothing already stored is lost. New submissions fail with `database or disk is full`, a task that ends stays `running` until there is space, and a daemon that is starting says that the disk is full and tries again every 5 seconds. Free some space and it goes on by itself. You can delete old backups, `state.sqlite.v*.bak`. Never delete `state.sqlite`, or the `-wal` and `-shm` files next to it.

Nothing rotates `logs/daemon.log`, which holds only startup errors and warnings. You can empty it while the daemon runs:

```sh
truncate -s 0 ~/.config/goworker/logs/daemon.log
```

## Upgrade

Replace the `goworker` binary when no task is running, and install the service again. That restarts the daemon with the new one.

```sh
goworker status
goworker service install
```

A new version upgrades the database when it starts, and first saves the old one as `state.sqlite.v<old>.bak`. An older binary refuses an upgraded database. To go back:

1. Run `goworker service uninstall`.
2. Move `state.sqlite` and its `-wal` and `-shm` files away, and copy the backup to `state.sqlite`.
3. Put the old binary back and run `goworker service install`.

What happened after the upgrade is lost.

## Back up or move the state

Copy the state directory only while the daemon is stopped, and keep the copy private: it holds everything your tasks read and wrote.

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
