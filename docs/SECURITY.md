# Security

What the daemon protects, how operator actions are authorized, and what remains the operator's responsibility.

## Trust model

GoWorkerAI is a local control plane for one operator. The daemon owns a private state directory (mode 0700). It refuses to start when group or others can open that directory. It listens on the Unix socket `STATE_DIR/hub.sock` (mode 0600), so only the user who owns the state directory can connect. Agents run as child processes of that same user.

## Operator token

At every start the daemon writes a new random 256-bit token to `STATE_DIR/operator.token` with mode 0600, replacing any earlier file, and removes it on shutdown.

- Every operator request, reads included, must send `Authorization: Bearer <token>`. Agents know where the socket is, and an open read would show them the inputs, logs and diffs of every task. A request without credentials gets `401 OPERATOR_TOKEN_REQUIRED`.
- Any credential other than the current operator token or a live [scoped token](#scoped-tokens) is refused on every operator route, reads included. An unknown or stale token gets `401 OPERATOR_TOKEN_INVALID`. A live agent token gets `403 FORBIDDEN_AGENT`.
- The CLI, the desktop app, the operator MCP server (`goworker mcp`), and the [Go client](../client/README.md) read the token from the state directory on each request. You never handle it, and they keep working after the daemon restarts.

## Scoped tokens

`operator.token` allows everything. An external agent that submits and follows work, such as a coordinator in another tool, can get a token that cannot decide for you. You never need one for your own use.

```sh
goworker token create reviewer-bot --expires 72h   # prints the path of the new file, never the secret
GOWORKER_OPERATOR_TOKEN_FILE=/path/printed/above goworker whoami
goworker token list
goworker token revoke reviewer-bot
```

- With `GOWORKER_OPERATOR_TOKEN_FILE` set, the CLI and `goworker mcp` use that file and never fall back to `operator.token`. The desktop app ignores the variable.
- There is one scope, `operate`: submit, resubmit, and repin tasks, mark them handled, fire triggers, request changes at an approval, answer the questions of the agents of the tasks that this same token submitted and those below them, and cancel the tasks that this same token submitted (without `--tree`). It also reads everything the operator can.
- Everything else needs `operator.token` and is answered with `403 PERSON_REQUIRED` (CLI exit 6): approve, reject, approve the start of a task and turn that approval on or off, choose the path of a decision, deliver, apply configuration, stop, resume, pause, recover, prune, autonomy, trying, starting, pausing or resuming triggers, giving a trigger its mail password, and creating or revoking tokens. A scoped token can still list tokens. The [endpoint table](API.md#endpoints) lists each route.
- A token expires after 30 days unless `--expires` says otherwise. An expired or revoked token is refused from the next request on.
- A name is 1 to 32 lowercase letters, digits, hyphens, or underscores, and starts with a letter or digit. A name is never reused, so a name in the audit log always means the same token.
- The secret is written once to `STATE_DIR/tokens/NAME.token` (mode 0600, never over an existing file). The store keeps its SHA-256, never the secret. Neither appears in output, events, or logs. Revoking deletes the file.

Audit events name their actor: `operator` (whoever holds `operator.token`), `token` with its name, `agent` with the task it works for, or `auto` (the daemon, by your rules). See [Actors](API.md#actors).

This protects against a well-behaved or confused agent that calls the wrong command, and it shows afterwards who did what. It does not contain a hostile process of your own OS user, which can read `operator.token` instead; see [Residual risk](#residual-risk).

## What agents receive

Each agent attempt gets its own bearer token. It is accepted only on the `/agent/v1/` routes and revoked when the attempt ends. See [Agent CLI](AGENT_CLI.md).

- Beyond the adapter's environment allowlist, the daemon passes an agent only `GOWORKER_SOCKET` and `GOWORKER_AGENT_TOKEN_FILE`.
- The operator token is never passed.
- `GOWORKER_STATE_DIR` and `GOWORKER_OPERATOR_TOKEN_FILE` are withheld from every agent, script, and MCP server process, even when an adapter asks for them.
- A tool definition that names either one in `env`, as a variable or as an `env:` source, fails validation when the configuration is published.
- A revision stored before that rule still loads, and the operator can publish a corrected one over it. The daemon withholds those entries when it starts the script or MCP server, brokered or direct, and logs the withheld names.
- The hub that launches agents never holds the operator token.
- GoWorkerAI supplies bounded [project instructions](CONFIGURATION.md#project-instructions) to new Claude Code, Codex, and Antigravity conversations. The daemon reads those files and their in-repository imports from the task's starting commit, so a change under review cannot rewrite the instructions supplied by the daemon. The prompt tells the model that project instructions cannot change the task, tools, or approvals. Claude Code still runs with repository hooks and permission settings disabled. Codex and Antigravity separately discover their native rules in the current workspace.

## Git writes

The daemon writes only to local repositories, unless you allow an action to push. It creates `goworker/` branches and `refs/goworker/` refs.

An [`open_pull_request` action](CONFIGURATION.md#actions) is the only thing that pushes. It needs `rails.git.push: allow`, off by default, and a publication that turns it on for an existing workflow needs your confirmation. It pushes only the work of the task to `origin`, without force, to a branch with the name of the task branch or the one in `branch`. A push to the one in `branch` can only make it, never move it, and that name cannot be a protected branch or the target of the pull request. It uses the access that Git and the `gh` command of your user already have, which GoWorkerAI does not read or store. `ready_pull_request` only uses `gh`, and only on an open pull request.

It moves another branch only to [deliver work](CONFIGURATION.md#delivery-into-a-branch). It moves a protected branch only when the request repeats its name, which the hub never does on its own. If your checkout has the target branch, it is fast-forwarded and your files change.

A delivery runs the project check on the merged work with your user's permissions, as every check step does. The Git commands of the daemon run no hooks.

## Cloning a repository

**Clone from a URL…** in the window runs `git clone` as the user of the window, with the access that Git already has there.

- It takes only `https://` and SSH addresses. The other forms can read local files or run programs.
- It refuses an address with a password, drops the user name of an HTTPS one, creates no keys and asks for none. A key that you add for it is a file of yours, which agents may be able to read; see [Residual risk](#residual-risk). A deploy key that can only read one repository is enough, unless a workflow opens pull requests.

## Task workspaces

Each task works in its own Git repository inside `STATE_DIR/workspaces/TASK`, and so does the check of a delivery in `STATE_DIR/deliveries/TASK`.

What is isolated:

- **Your branches, tags, stash, configuration, index, and checkout.** Nothing an agent does with Git in its workspace reaches them: a commit, a new or deleted branch, `git gc`, or `git config` stays there. The workspace has no remote.
- **What you review and what is delivered.** The daemon computes the diff and the delivered commit from the files in the workspace, against the starting commit it recorded, through your project's repository. It never opens the workspace's `.git`, so refs, configuration, hooks, attributes, excludes, alternates, or replace refs that an agent puts there have no effect, and no command named there runs. It does not enter repositories nested in the workspace either: they count as the commit they have checked out. The agent's own commits do not arrive.

Commands of an `edit_and_run` agent can also write `STATE_DIR/build-cache/PROJECT`, the Go build cache that the agents of a project share. The setup, checks and lint that the daemon runs use another, `STATE_DIR/build-cache/.checks-PROJECT`, which the sandbox of no agent can write, so an agent cannot change their result through its own.

What is not isolated:

- **Your files, from an agent without a command sandbox.** The workspace is a directory, not a jail. An agent that can run commands outside its provider's sandbox can reach any path you can, including your project and its `.git`. The [access table](CONFIGURATION.md#access-and-network) says what confines each provider.
- **Reading.** The workspace names your project's object directory, where every commit of the project can be read, also of other branches.
- **Tracked `.gitignore` and `.gitattributes` files.** They are part of the work, so they apply: an ignored file is missing from the diff, and a file marked as binary is shown as a binary patch. The change to these files is in the diff.
- **Programs that you configured.** Git filters from your own or the project's configuration, such as Git LFS, run on the workspace files with your permissions, as the project check does. If such a command names a script by a path relative to the checkout, it runs the version in the workspace, which an agent may have changed.
- **Workspaces from earlier versions.** A task that started before an upgrade from linked worktrees finishes in its worktree, which shares your repository until the task ends.

## The window in a browser

A build of the window with the tag `server` answers a browser on `localhost` instead of opening a window. It acts with the operator token and asks for no password, so whoever reaches its port decides as you. Keep it on the loopback interface, which is its default, and reach it from another machine through SSH.

Other sites open in the same browser can send requests to that port too. The page refuses every change that another site asks for, and does not show inside another page.

## Secrets of tools

A [tool](CONFIGURATION.md#tools) can sign in with a key that the configuration names as `secret:NAME`.

- The daemon keeps it in `STATE_DIR/secrets`, in a file with mode 0600 that is not encrypted. It is not in the configuration, the database, the logs, or any answer of the API, which only lists names. It is deleted when no tool names it.
- For a brokered server, for mail and for a webhook, whose address is the secret, the daemon uses the key and the agent never gets it. A `direct` server gets its environment from the agent CLI. What can read files as you can read it; see [Residual risk](#residual-risk).
- A webhook takes whatever the agent writes to the one address that you gave. The agent cannot choose another.
- An [action step](CONFIGURATION.md#actions) asks for one exact use of a tool, and the approval does not serve for another. With `approval: never` it acts on what an agent wrote without anybody reading it first.
- A tool with `effect: false` acts without asking you. What an agent reads, such as an issue or a web page, can try to make it misuse a tool. Expose only the tools that the team needs, use keys with few permissions, and keep the recipients of a mail tool short.

## A setup from someone else

A [shared setup](CONFIGURATION.md#sharing-a-setup) brings instructions for your agents, code, and commands of the projects. Read them before you accept, as you would with a program: they run on your computer, with your permissions. The daemon also asks you to confirm the new permissions.

## Tools made of code

A [tool made of code](CONFIGURATION.md#tools-made-of-code) runs on this computer, with your permissions.

- It is not in a jail. The code can read your files and reach the internet, so read what you did not write. Code that comes from a file does not run, not even its examples, until you say that you have read it.
- Agents can use a tool, and cannot write or change one: that needs the operator token.
- It gets the inputs, the keys that it names, and a short list of environment variables. The daemon hides the values of the keys from what the tool prints and answers.
- The examples of a tool that acts outside are a rehearsal: the requests of the usual HTTP client get the answer that you wrote. The rehearsal protects from a mistake, not from code that wants to harm.
- A tool with `outside: true` acts without asking you when a member has it. The window says so where you give it.
- The same goes for a [step that uses it](CONFIGURATION.md#tool-steps): put your review before it to see what goes out. What it receives can come from an agent, or from whoever wrote the issue or the mail that started the task.

## Mail passwords

A [mail trigger](CONFIGURATION.md#triggers) signs in with an app password that you give once.

- The daemon keeps it in `STATE_DIR/mail`, in a file with mode 0600 that is not encrypted. It is not in the configuration, the database, the logs, or any answer of the API.
- The file belongs to one address on one server. After a change of either, the password is asked again, so a configuration cannot send it to another server. It is deleted when no trigger uses the mailbox.
- The connection always uses TLS with a valid certificate, and no command that changes the mailbox is ever sent.
- An app password opens the whole mailbox, and what can read files as you can read it; see [Residual risk](#residual-risk). A mailbox made only for GoWorkerAI limits what is at stake, and you can revoke the password at your provider at any time.
- Who can write from an allowed address can start tasks with any text. The [rails](CONFIGURATION.md#admission-rails), the limits of the trigger and your approvals apply to them like to any other task.

## Webhooks

[Webhooks](CONFIGURATION.md#webhooks) let other programs start tasks. They are off until the configuration turns them on, and turning them on or widening who can reach them needs a confirmation.

- They have their own port and one route, `POST /hooks/ID`. The control API is not there: no request to that port can approve, read or change anything, and the answer to one never says which task started.
- Every request needs the key of its trigger, 32 random bytes. The daemon accepts it only in a header, because addresses end up in logs, or as a signature that does not carry it. A wrong key, a trigger without a key and one that does not exist get the same answer.
- `computer` and `outside` listen only on the loopback interface, and answer only when they are asked for as this computer (`localhost` or `127.0.0.1`), or also by the published address with `outside`. So a tunnel started by mistake gets no answer under its own address. One that renames its requests to `localhost` looks like a program of this computer: only the key stops it. `network` drops senders whose address is not private, before they can say anything. The range `100.64.0.0/10` counts as not private, because internet providers share it among their customers.
- The network always uses TLS. The daemon signs its certificate with an authority of its own, which can only vouch for private addresses and `.local` names: a device that trusts it does not trust it for any other site.
- The key and the authority are in `STATE_DIR/webhooks`, in files with mode 0600 that are not encrypted. They are not in the configuration, the database or the logs. The key is deleted with its trigger. Making or replacing one needs `operator.token`.
- Requests are bounded in size, time and number, and those with a wrong key are not written to the database.
- The provider of a tunnel can read the key and the text if it ends TLS on its servers. A signature protects at least the key.
- A leaked key starts tasks of its trigger, with any text, up to its required limit. It opens nothing else. The [rails](CONFIGURATION.md#admission-rails) and your approvals apply to those tasks like to any other.

## Residual risk

The operator token stops a process from performing operator actions just because it can reach the socket. It is not a boundary between processes of the same OS user:

- The socket and token file live in the state directory, and `GOWORKER_SOCKET` reveals its location. A process of the same user that can read files there, such as an agent with a shell on a profile with `isolation: none` and unrestricted file access, can read `operator.token` and act as the operator.
- Withholding `GOWORKER_STATE_DIR` does not hide the default location. When the daemon uses the default state directory, an agent with a shell and `isolation: none` can run the ordinary CLI, such as `goworker approve`, and the CLI loads the token from that directory on its own, exactly as it does for the operator. The same holds for the confirmation of a protected branch: the daemon checks that the request names the branch, not that a person typed it.
- The same process can read any file in `STATE_DIR/tokens` and act under that name. The audit names the token that was used, not who used it: `operator` means someone who could read `operator.token`, not proof of a person.
- What keeps `operator.token` from an agent is its provider's own limits.
  - **Claude Code.** Its file tools stay in the workspace. For `edit_and_run` the daemon tells its command sandbox to refuse reads of `operator.token`, `tokens`, `secrets`, `tools`, `mail`, `webhooks`, `deliveries`, the database and its backups, and the artifacts and workspaces of other tasks.
  - **Codex.** GoWorkerAI uses no such setting. Its commands can read any file you can, the token, the keys of the tools, the mail passwords, the webhook keys and the database included.
  - **Antigravity.** On macOS, keep the state directory inside your home, where the sandbox hides it apart from the workspace. On Linux, Bubblewrap exposes only the task workspace, dedicated build cache when supplied, Gemini sign-in and session data, system runtime files, and private temporary storage. It never exposes the host `/proc`: agents get a new one that shows only the processes of the sandbox, or, where the system refuses to mount it, only a link to the `agy` executable.
    The Linux startup check verifies that denied workspace ancestors contain only the directories needed to reach the task workspace.
  - Keep secrets out of task inputs.
- A scoped token still spends your quota: it can submit work and fire triggers up to the [rails](CONFIGURATION.md#admission-rails) and budgets you set, and automatic approval and delivery treat that work like any other.

Real isolation needs a sandbox that denies agents access to the state directory, or agents that run as a different OS user. The daemon's own `isolation` setting supports only `none`. Provider sandboxes apply according to the adapter. Keep profiles that can run arbitrary commands to trusted, supervised work, and keep coordinator profiles at `access: read_only`.

After each agent step with read-only access, GoWorkerAI compares the Git tree of the workspace with the one from before the step: if they differ, the task fails with `read_only_changed` and the names of the files, delivers nothing, and saves only the work of the earlier steps. This check does not cover files that Git ignores or the inside of submodules and nested repositories.

## Reporting

See [Contributing](CONTRIBUTING.md#reporting-security-issues).
