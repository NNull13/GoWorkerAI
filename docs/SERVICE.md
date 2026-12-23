# Run GoWorkerAI on a Linux server

How to keep the daemon running on a machine that nobody looks at, and what to do when it restarts, fills its disk, needs an upgrade or moves. The commands use systemd and the default state directory, `~/.config/goworker`; with another one, pass `--state-dir DIR` before each `goworker` command. To work from another machine, see [A daemon on another machine](REMOTE.md).

## Install the service

```sh
goworker service install
sudo loginctl enable-linger "$USER"
goworker service status
```

Run `install` in a terminal where the agent CLIs work, because the service keeps its `PATH`. Without `enable-linger`, systemd stops your services a few seconds after your last session ends, SSH included, and starts none at boot; `goworker service status` says so when that is your case.

`install` returns when the daemon answers. If it does not answer in 30 seconds, the command fails and names the log with the reason.

## After a restart

The daemon starts at boot and goes on with its queue. A task that was running when the machine stopped is `interrupted`: its workspace is kept, its project is held, and `goworker inbox` shows the commands that release it.

```sh
goworker recover show TASK
goworker recover retry TASK
```

After a crash or a power cut, dispatch is paused as well, because an agent may have been left half way: recover the tasks and run `goworker resume`. Tasks that were queued or waiting for a decision need nothing.

A crash in the instant a task ends can leave its branch, `goworker/TASK`, although the task is `interrupted`. The retry does the work again in a branch of its own, so once it is done you can delete the old one with `git branch -D goworker/TASK`.

## Disk space

The state directory holds the database, the logs and diffs of each task, and one workspace for each open task. A finished task leaves a few KB in the database for good and its logs until they are pruned, by default after 30 days or above 5 GiB. `goworker storage stats` shows their size, and [Retention](CONFIGURATION.md#retention) changes the limits. Workspaces usually take the most: each one is a checkout of the project, plus whatever its checks build, until the task ends.

When the disk is full:

- New submissions fail with `database or disk is full`, and nothing already stored is lost.
- A task that ends meanwhile stays `running` until there is space, and then fails or is interrupted with that reason.
- The daemon does not start, and says that the disk is full. The service tries again every 5 seconds.

Free some space and it goes on by itself. Files that you can delete safely are old backups, `state.sqlite.v*.bak`. Never delete `state.sqlite`, or the `-wal` and `-shm` files next to it.

`logs/daemon.log` holds only startup errors and warnings, so it stays small, but nothing rotates it. You can empty it while the daemon runs:

```sh
truncate -s 0 ~/.config/goworker/logs/daemon.log
```

## Upgrade

Installing the service again restarts the daemon with the new binary. Do it when no task is running, since a running one is interrupted.

```sh
goworker status
# Replace the goworker binary, then:
goworker service install
goworker service status
```

A new version upgrades the database when it starts and first saves the previous one as `state.sqlite.v<old>.bak`. An older binary refuses the upgraded database. To go back, stop the service, move `state.sqlite` and its `-wal` and `-shm` files away, copy the backup to `state.sqlite`, put the old binary back, and install the service again. What happened after the upgrade is lost.

## Back up or move the state

Copy the directory only while the daemon is stopped. The copy must stay private: the daemon refuses a state directory that other users can read, and `chmod 700` on it fixes that.

```sh
goworker service uninstall
(umask 077; tar -C ~/.config -cpf goworker-state.tar goworker)
# Copy the archive and the projects to the new machine, and there:
mkdir -p ~/.config
tar -C ~/.config -xpf goworker-state.tar
goworker service install
```

`uninstall` only removes the service, never the state. The archive holds everything your tasks read and wrote, so keep it private and delete it when you are done. Run the daemon on one copy only.

- **Tasks waiting for a decision** can move, with their diffs and workspaces, when each project stays at the same path. Copy the project directories themselves: a `git clone` leaves out the `goworker/` branches and refs that open tasks use.
- **If a project changes its path**, finish or cancel its open tasks before you move it, then change `root` in the manifest and publish it.
- **Agent CLIs** keep their sign-in outside the state directory. Install them on the new machine and sign in again.
- **Refs left behind:** a task that ends after the move can leave a ref under `refs/goworker/` in the project. It is harmless; see [Durable task state](STATE.md) to delete it.
