# Use a daemon on another machine

Run the daemon and the agents on one machine, such as a Raspberry Pi or a home server. Use the command and the window from yours. The daemon never listens on the network. SSH forwards its Unix socket.

Both machines need macOS or Linux and the same `goworker` build. Yours needs an SSH login to the other one without a password prompt, such as a key in your SSH agent.

## On the machine that runs the agents

1. [Install](../README.md#install) `goworker`, Git and the agent CLIs, and sign in to them.
2. Start the daemon as a service. The second command is for Linux, where the daemon would stop with your last SSH session:

   ```sh
   goworker service install
   sudo loginctl enable-linger "$USER"
   ```

3. Clone your repository there and publish its configuration. Every path in it is a path on this machine:

   ```sh
   goworker init --dir "$HOME/app"
   goworker config apply "$HOME/app/goworker.yaml"
   ```

## On your machine

From a checkout of GoWorkerAI, open the tunnel and leave it running:

```sh
scripts/remote-tunnel.sh pi /home/pi/.config/goworker "$HOME/.goworker-pi"
```

The arguments are:

- the SSH host;
- the absolute path of the state directory there (on macOS, `~/Library/Application Support/goworker`);
- a new directory here with a short path, because a Unix socket path has a length limit. The script refuses a directory that holds `state.sqlite`, the state of a daemon on this machine.

The script keeps the forwarded `hub.sock` and a copy of `operator.token` in that directory. When the connection drops or the daemon restarts, it connects again and renews both.

In another terminal, point `goworker` at that directory and work as usual:

```sh
export GOWORKER_STATE_DIR="$HOME/.goworker-pi"
echo '{"issue": "Describe the bug."}' | goworker submit fix-issue --project app --input -
goworker inbox
goworker approve TASK
goworker deliver TASK
```

The window, opened with that variable, uses the same daemon. With the tunnel down, it says so. It connects again by itself when the tunnel returns.

A delivery moves a branch of the repository on the other machine. Here the branch is `develop`. Bring it to yours over the same login:

```sh
git fetch pi:app develop
```

## Keep the token private

Whoever holds `operator.token` reads every task and decides as you. An agent that runs on your machine as your user can read the copy too.

- The script creates the directory with mode 0700 and the token with mode 0600.
- Do not copy them elsewhere.
- When you stop using the tunnel, delete the directory.
- Restarting the daemon makes any copy of the token useless.

## Limits

- The SSH server must allow socket forwarding. In OpenSSH this is `AllowStreamLocalForwarding`, which is on by default.
- The first-run card of the window looks for the project on your machine. Publish the first configuration from the other machine, as above.
- **Copy checkout command** names a path on the other machine.
- `goworker doctor`, `goworker init`, `goworker projects add`, `goworker config validate`, `goworker config try`, `goworker service` and `goworker eval` look at the machine where you run them.
