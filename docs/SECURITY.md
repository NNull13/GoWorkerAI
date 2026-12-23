# Security

What the daemon protects, how operator actions are authorized, and what remains the operator's responsibility.

## Trust model

GoWorkerAI is a local control plane for one operator. The daemon owns a private state directory (mode 0700) and listens on the Unix socket `STATE_DIR/hub.sock` (mode 0600), so only the user who owns the state directory can connect. Agents run as child processes of that same user.

## Operator token

At every start the daemon writes a new random 256-bit token to `STATE_DIR/operator.token` with mode 0600, replacing any earlier file, and removes it on shutdown.

- Every operator request that changes state must send `Authorization: Bearer <token>`. This covers approving, rejecting, requesting changes, delivering, cancelling, applying configuration, recovery actions, resuming the hub, pruning storage, and submitting tasks.
- Reads (`GET`) need no token.
- A request that sends any credential other than the current operator token or a live [scoped token](#scoped-tokens) is refused on every operator route, reads included: `401 OPERATOR_TOKEN_INVALID` for an unknown or stale token, `403 FORBIDDEN_AGENT` for a live agent token. A request that changes state without credentials gets `401 OPERATOR_TOKEN_REQUIRED`.
- The CLI, the desktop app, the operator MCP server (`goworker mcp`), and the [Go client](../client/README.md) read the token from the state directory on each request that changes state, so they keep working after the daemon restarts. Reads are sent without it.

## Scoped tokens

`operator.token` allows everything. An external agent that submits and follows work, such as a coordinator in another tool, can get a token that cannot decide for you. You never need one for your own use.

```sh
goworker token create reviewer-bot --expires 72h   # prints the path of the new file, never the secret
GOWORKER_OPERATOR_TOKEN_FILE=/path/printed/above goworker whoami
goworker token list
goworker token revoke reviewer-bot
```

- With `GOWORKER_OPERATOR_TOKEN_FILE` set, the CLI and `goworker mcp` use that file and never fall back to `operator.token`. The desktop app ignores the variable.
- There is one scope, `operate`: submit, resubmit, and repin tasks, mark them handled, fire triggers, request changes at an approval, and cancel the tasks that this same token submitted (without `--tree`). Reads need no token, so there is no read-only one.
- Everything else needs `operator.token` and is answered with `403 PERSON_REQUIRED` (CLI exit 6): approve, reject, deliver, apply configuration, resume, pause, recover, prune, autonomy, pausing or resuming triggers, and managing tokens. The [endpoint table](API.md#endpoints) lists each route.
- A token expires after 30 days unless `--expires` says otherwise. An expired or revoked token is refused from the next request on. A name is 1 to 32 lowercase letters, digits, hyphens, or underscores, and is never reused, so a name in the audit log always means the same token.
- The secret is written once to `STATE_DIR/tokens/NAME.token` (mode 0600, never over an existing file). The store keeps its SHA-256, never the secret, and neither appears in output, events, or logs. Revoking deletes the file.

Audit events name their actor: `operator` (whoever holds `operator.token`), `token` with its name, `agent` with the task it works for, or `auto` (the daemon, by your rules). See [Actors](API.md#actors).

This protects against a well-behaved or confused agent that calls the wrong command, and it shows afterwards who did what. It does not contain a hostile process of your own OS user, which can read `operator.token` instead; see [Residual risk](#residual-risk).

## What agents receive

Each agent attempt gets its own bearer token, accepted only on the `/agent/v1/` routes and revoked when the attempt ends; see [Agent CLI](AGENT_CLI.md). The daemon passes an agent only `GOWORKER_SOCKET` and `GOWORKER_AGENT_TOKEN_FILE` beyond the adapter's environment allowlist. The operator token is never passed, and `GOWORKER_STATE_DIR` and `GOWORKER_OPERATOR_TOKEN_FILE` are withheld from every agent, script, and MCP server process even when an adapter asks for them. Tool definitions that name either in `env`, as a variable or as an `env:` source, fail validation when the configuration is published. A revision stored before that rule still loads, so the operator can publish a corrected one over it, and the daemon withholds those entries when it starts the script or MCP server, brokered or direct, and logs the withheld names. The hub that launches agents never holds the operator token.

## Git writes

The daemon writes only to local repositories and has no push operation. It creates `goworker/` branches, and it moves another branch only to [deliver work](CONFIGURATION.md#delivery-into-a-branch), and a protected one only when the request repeats its name, which the hub never does on its own. A delivery runs the project check on the merged work with your user's permissions, as every check step does. The daemon runs no Git hooks at all.

## Task workspaces

Each task works in its own Git repository inside `STATE_DIR/workspaces/TASK`, and so does the check of a delivery in `STATE_DIR/deliveries/TASK`.

What is isolated:

- **Your branches, tags, stash, configuration, index, and checkout.** Nothing an agent does with Git in its workspace reaches them: a commit, a new or deleted branch, `git gc`, or `git config` stays there. The workspace has no remote.
- **What you review and what is delivered.** The daemon computes the diff and the delivered commit from the files in the workspace, against the starting commit it recorded, through your project's repository. It never opens the workspace's `.git`, so refs, configuration, hooks, attributes, excludes, alternates, or replace refs that an agent puts there have no effect, and no command named there runs. It does not enter repositories nested in the workspace either: they count as the commit they have checked out. The agent's own commits do not arrive.

What is not isolated:

- **Your files, from an agent without a command sandbox.** The workspace is a directory, not a jail. An agent that can run commands outside its provider's sandbox can reach any path you can, including your project and its `.git`. The [access table](CONFIGURATION.md#access-and-network) says what confines each provider.
- **Reading.** The workspace names your project's object directory, where every commit of the project can be read, also of other branches.
- **Tracked `.gitignore` and `.gitattributes` files.** They are part of the work, so they apply: an ignored file is missing from the diff, and a file marked as binary is shown as a binary patch. The change to these files is in the diff.
- **Programs that you configured.** Git filters from your own or the project's configuration, such as Git LFS, run on the workspace files with your permissions, as the project check does. If such a command names a script by a path relative to the checkout, it runs the version in the workspace, which an agent may have changed.
- **Workspaces from earlier versions.** A task that started before an upgrade from linked worktrees finishes in its worktree, which shares your repository until the task ends.

## Residual risk

The operator token stops a process from performing operator actions just because it can reach the socket. It is not a boundary between processes of the same OS user:

- The socket and token file live in the state directory, and `GOWORKER_SOCKET` reveals its location. A process of the same user that can read files there, such as an agent with a shell on a profile with `isolation: none` and unrestricted file access, can read `operator.token` and act as the operator.
- Withholding `GOWORKER_STATE_DIR` does not hide the default location. When the daemon uses the default state directory, an agent with a shell and `isolation: none` can run the ordinary CLI, such as `goworker approve`, and the CLI loads the token from that directory on its own, exactly as it does for the operator. The same holds for the confirmation of a protected branch: the daemon checks that the request names the branch, not that a person typed it.
- The same process can read any file in `STATE_DIR/tokens` and act under that name. The audit names the token that was used, not who used it: `operator` means someone who could read `operator.token`, not proof of a person.
- Reads need no credential, so whatever can connect to the socket can read every task of every project: inputs, events, step logs, diffs, check results and reports, and the active configuration. Agents get the socket's path in `GOWORKER_SOCKET` so that they can use the `/agent/v1/` routes, and the operator routes refuse a request that carries their agent token, but an agent can leave the token out. A provider sandbox that hides the state directory's files therefore does not keep an agent from reading other tasks through the socket. Keep secrets out of task inputs, and treat what any task sees as visible to every agent you run.
- A scoped token still spends your quota: it can submit work and fire triggers up to the [rails](CONFIGURATION.md#admission-rails) and budgets you set, and automatic approval and delivery treat that work like any other.

Real isolation needs a sandbox that denies agents access to the state directory, or agents that run as a different OS user. The daemon does not provide either today: `isolation` supports only `none`. Keep profiles that can run arbitrary commands to trusted, supervised work, and keep coordinator profiles at `access: read_only`.

## Reporting

See [Contributing](CONTRIBUTING.md#reporting-security-issues).
