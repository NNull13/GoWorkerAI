# A daemon on another machine

Run the daemon and the agents on one machine, such as a Raspberry Pi or a home server, and use the CLI and the desktop app from another. The daemon never listens on the network: SSH forwards its Unix socket to a directory on your machine.

Both machines need macOS or Linux and an SSH login from yours to the other one without a password prompt, such as a key in your agent. Use the same `goworker` build on both.

## On the machine that runs the agents

1. Install `goworker` (see [Install](../README.md#install)) and Git, and the agent CLIs you want, signed in.
2. Start the daemon as a service. On Linux, let your user's services run without a login session, or the daemon stops when your last SSH session ends:

   ```sh
   goworker service install
   sudo loginctl enable-linger "$USER"
   ```

3. Clone the repository there, write its manifest, review it and publish it. Every path in a manifest is a path on this machine:

   ```sh
   goworker init --dir "$HOME/app"
   goworker config apply "$HOME/app/goworker.yaml" --expect current
   ```

4. Note the state directory. By default it is `~/.config/goworker` on Linux and `~/Library/Application Support/goworker` on macOS.

## On your machine

From a checkout of this repository, open the tunnel and leave it running. The arguments are the SSH host, the absolute path of the state directory there, and a new directory here with a short path:

```sh
scripts/remote-tunnel.sh pi /home/pi/.config/goworker "$HOME/.goworker-pi"
```

It keeps two files in the local directory: the forwarded `hub.sock` and a copy of `operator.token`. The daemon writes a new token at every start, so the script copies it again when the daemon restarts, and it connects again when the connection drops.

In another terminal, point the CLI at that directory and work as usual:

```sh
export GOWORKER_STATE_DIR="$HOME/.goworker-pi"
echo '{"issue": "Describe the bug."}' > request.json
goworker submit fix-issue --project app --input request.json
goworker inbox
goworker diff TASK
goworker approve TASK
goworker deliver TASK
```

The desktop app uses the same directory when you start it with that variable. If the tunnel is down, it says so and connects by itself once the tunnel is back. It never starts a daemon in a directory that holds a socket or a token and no database.

A delivery moves a branch of the repository on the other machine. Bring it to yours over the same SSH login, without a push:

```sh
git fetch pi:app develop
```

## Keep the token private

`operator.token` lets its holder read every task and approve, deliver and change the configuration as you. The script creates the local directory with mode 0700 and the token with mode 0600. Do not copy either of them elsewhere, into a shared or synced folder, or into a repository. An agent that runs on your machine as your own user can read them too. When you stop using the tunnel, delete the local directory; restarting the daemon makes any copy of the token useless.

## Limits

- The first-run card of the desktop app looks for the project on your machine, so publish the first manifest from the other one, as above. Later edits in **Team** and **Flows** work through the tunnel.
- **Copy checkout command** names the path on the other machine.
- `goworker doctor`, `goworker init`, `goworker config validate`, `goworker service` and `goworker eval` look at the machine where you run them.
- The SSH server must allow socket forwarding (`AllowStreamLocalForwarding`, on by default in OpenSSH).
