# Security

What the daemon protects, how operator actions are authorized, and what remains the operator's responsibility.

## Trust model

GoWorkerAI is a local control plane for one operator. The daemon owns a private state directory (mode 0700) and listens on the Unix socket `STATE_DIR/hub.sock` (mode 0600), so only the user who owns the state directory can connect. Agents run as child processes of that same user.

## Operator token

At every start the daemon writes a new random 256-bit token to `STATE_DIR/operator.token` with mode 0600, replacing any earlier file, and removes it on shutdown.

- Every operator request that changes state must send `Authorization: Bearer <token>`. This covers approving, rejecting, requesting changes, delivering, cancelling, applying configuration, recovery actions, resuming the hub, pruning storage, and submitting tasks.
- Reads (`GET`) need no token.
- A request that sends any credential other than the current operator token is refused on every operator route, reads included: `401 OPERATOR_TOKEN_INVALID` for an unknown or stale token, `403 FORBIDDEN_AGENT` for a live agent token. A request that changes state without credentials gets `401 OPERATOR_TOKEN_REQUIRED`.
- The CLI, the desktop app, the operator MCP server (`goworker mcp`), and the [Go client](../client/README.md) read the token from the state directory on each request that changes state, so they keep working after the daemon restarts. Reads are sent without it.

## What agents receive

Each agent attempt gets its own bearer token, accepted only on the `/agent/v1/` routes and revoked when the attempt ends; see [Agent CLI](AGENT_CLI.md). The daemon passes an agent only `GOWORKER_SOCKET` and `GOWORKER_AGENT_TOKEN_FILE` beyond the adapter's environment allowlist. The operator token is never passed, and `GOWORKER_STATE_DIR` is withheld from every agent, script, and MCP server process even when an adapter asks for it. Tool definitions that name it in `env`, as a variable or as an `env:` source, fail validation when the configuration is published. A revision stored before that rule still loads, so the operator can publish a corrected one over it, and the daemon withholds those entries when it starts the script or MCP server, brokered or direct, and logs the withheld names. The hub that launches agents never holds the operator token.

## Git writes

The daemon writes only to local repositories and has no push operation. It creates `goworker/` branches, and it moves another branch only to [deliver work](CONFIGURATION.md#delivery-into-a-branch), and a protected one only when the request repeats its name, which the hub never does on its own. A delivery runs the project check on the merged work with your user's permissions, as every check step does. Git hooks of the project do not run when the daemon moves a branch or fast-forwards your checkout. A `post-checkout` hook still runs when it creates a worktree, with the same allowlisted environment as agents.

## Residual risk

The operator token stops a process from performing operator actions just because it can reach the socket. It is not a boundary between processes of the same OS user:

- The socket and token file live in the state directory, and `GOWORKER_SOCKET` reveals its location. A process of the same user that can read files there, such as an agent with a shell on a profile with `isolation: none` and unrestricted file access, can read `operator.token` and act as the operator.
- Withholding `GOWORKER_STATE_DIR` does not hide the default location. When the daemon uses the default state directory, an agent with a shell and `isolation: none` can run the ordinary CLI, such as `goworker approve`, and the CLI loads the token from that directory on its own, exactly as it does for the operator. The same holds for the confirmation of a protected branch: the daemon checks that the request names the branch, not that a person typed it.
- The audit records task transitions and gate decisions, not an authenticated identity for each decision.

Real isolation needs a sandbox that denies agents access to the state directory, or agents that run as a different OS user. The daemon does not provide either today: `isolation` supports only `none`. Keep profiles that can run arbitrary commands to trusted, supervised work, and keep coordinator profiles at `access: read_only`.

## Reporting

See [Contributing](CONTRIBUTING.md#reporting-security-issues).
