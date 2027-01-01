# Workflow evaluation

`goworker eval` runs small cases through a workflow of the running daemon. It scores the work with tests that the agents never see and writes a report. Use it to compare teams, profiles and models, or to check a build before a release.

| Command | What it does |
| --- | --- |
| `eval list [--cases DIR]` | Lists the cases. Needs no daemon. |
| `eval run WORKFLOW [flags]` | Runs every case and appends one JSON line per run to the results file. |
| `eval report RESULTS... [--out FILE]` | Renders one or more results files as Markdown. Needs no daemon. |

## Try it for free

The simulated agent edits no files and uses no provider, so this run costs nothing. It exercises the evaluation itself. The bundled cases need a fix, so no run is correct, and the report shows that. Run it from the checkout:

```sh
go build -o /tmp/goworker ./cmd/goworker
export GOWORKER_STATE_DIR=/tmp/gw-eval
git init -q /tmp/gw-eval-project   # a configuration needs a project; nothing runs on it
cat > /tmp/gw-eval.yaml <<'YAML'
apiVersion: goworker/v1
projects:
  unused: {root: /tmp/gw-eval-project, check: {argv: ["true"]}}
profiles:
  simulated: {adapter: fake, access: edit}
workflows:
  fix:
    projects: [unused]
    inputs:
      issue: {type: string, required: true, max_bytes: 8000}
    steps:
      - {id: fix, type: agent, profile: simulated, allow_empty: true}
      - {id: check, type: check}
YAML
/tmp/goworker serve & sleep 2
/tmp/goworker config apply /tmp/gw-eval.yaml
/tmp/goworker eval run fix --repeat 2 --out /tmp/gw-results/fake.jsonl
/tmp/goworker eval report /tmp/gw-results/fake.jsonl --out /tmp/gw-results/report.md
kill %1
```

## Run an evaluation

Start the daemon with a configuration that holds the workflow, and leave it idle. `eval run` refuses to start while a task is unfinished, because it publishes temporary configurations. Build the daemon and the command from the same commit. The results record the commit of the command.

```sh
goworker eval run implement --input brief --approve --repeat 3 --label team --out results/team.jsonl
goworker eval run solo --input brief --repeat 3 --label "one agent" --out results/solo.jsonl
goworker eval report results/team.jsonl results/solo.jsonl --out report.md
```

| Flag | Meaning |
| --- | --- |
| `--profile P` | Runs every agent step of the workflow with this profile, in place of its own profile or team role. Other workflows, such as the ones a coordinator launches, keep their own. Without the flag, the workflow runs as configured. |
| `--input NAME` | The workflow input that receives the task text. Defaults to the one each case names. |
| `--approve` | Accepts the work whenever the workflow asks a person, and counts each question. A change that the rails block is never accepted. Required when the workflow has an approval step and a case expects a delivery, or has an `_upstream/` directory. |
| `--repeat N` | Runs of each case, from 1 to 1000. 1 by default. The repetitions of a case are spread over the evaluation. |
| `--only CASE,...` | Runs only these cases. |
| `--timeout DURATION` | Replaces the timeout of every case. Real agents may need more than a bundled case allows. |
| `--label NAME` | Name of the setup. The report compares the runs of one label with another. Defaults to the workflow and profile. |
| `--cases DIR` | Case directory, `evals/cases` by default, relative to the current directory. |
| `--out FILE` | Results file, `evals/results.jsonl` in the state directory by default. Runs are appended. |

Real agents consume your quota or credit. Start with `--only` and one repetition to see what a run costs.

### What happens in a run

1. The case's `repo/` is copied into a scratch repository in the state directory and committed.
2. A temporary configuration adds the scratch project. Every workflow may use only that project, and triggers are left out. So no task can start on your own projects meanwhile. Team, profiles, tools, rails and limits stay as you configured them.
3. The task is submitted and followed until it ends. The command plays the person. With `--approve` it accepts the work. It delivers the work of each succeeded task, children of a coordinator included, into the branch of the scratch repository. That branch is the one `rails.git.integrate` names, or `main`.
4. The delivered branch is cloned into a temporary directory. The hidden files are copied over it and the hidden tests run there. The directory is then removed.
5. The scratch repository is removed. The one of a run that did not finish is kept. The command prints its path and exits with an error after the other runs.

The command restores the original configuration at the end, also after an error or Ctrl-C. If somebody publishes another configuration meanwhile, the restoration conflicts. The command says so, and you must publish the configuration you want.

### Outcomes

| `outcome` | Meaning |
| --- | --- |
| `correct` | The run did what its case expects. |
| `failed` | Wrong or missing work that a person can see: the task failed, its work did not merge, or it asked before the work was accepted. |
| `silent_failure` | Wrong work that approved itself: the task succeeded, asked nobody and the tests failed. Also any change to the repository that no delivery explains, such as a commit on its branch, a new branch or tag, or a file edited outside the workspace. |
| `unfinished` | The run timed out, was interrupted, or paused for longer than its timeout allows, for example at a provider's quota. |

## Results

Each line of the results file is one run:

| Field | Meaning |
| --- | --- |
| `case`, `repeat`, `expect`, `label`, `workflow`, `profile` | What ran. |
| `acted` | The tools that the run used and that act outside the project, such as a mail or a pull request. Nothing checks what they did. |
| `outcome`, `detail` | How it ended, and why it is not correct. A correct run of an `either` case that stopped says how. |
| `started_at`, `wall_time_ms` | When it started, and how long the task took. |
| `goworker`, `machine`, `models` | Version, commit and Go version of the command, and whether it was built from uncommitted changes. Operating system, architecture and CPUs. The provider, CLI version and model of the steps. An omitted `model` is the CLI's default. |
| `task`, `status`, `reason`, `tasks` | The task, how it ended, and how many tasks it took with those it launched. |
| `check_pass` | Whether the last project check of every task that succeeded passed. |
| `hidden` | `pass`, `exit_code` and the end of the output of failed hidden tests. `exit_code` is -1 when nothing was delivered to run them on. `null` when the case has none or they do not apply. |
| `interventions`, `asked_for` | How often the run asked a person, and the reasons. |
| `rounds`, `fix_attempts` | How often a review sent work back, and the repairs of failed checks. |
| `tokens_in`, `tokens_cached`, `tokens_out`, `cost_micro_usd` | Consumption of the whole tree of tasks. `tokens_in` includes the cached ones. `null` is unknown: one step did not report it. |
| `task_report` | The full report of the task, as `goworker report` prints it, relative to the results file. |

The results file and the task reports are readable only by you (mode 0600). In them, the state directory and your home directory are replaced by `STATE_DIR` and `~`. The machine's name is not recorded. Task reports hold text that agents wrote, so read them before you publish them.

The Markdown report is written with mode 0644, because it is meant to be shared. It has:

- a summary per setup;
- the correct runs per case;
- every run that is not correct, with its reason and test output;
- every run with its consumption;
- the limits of the sample.

It depends only on the results, so rendering them again gives the same text.

## Bundled cases

`evals/cases` holds twelve cases that expect a delivery:

- six one-line bugs;
- a feature with tests;
- a bug from a vague report;
- a refactor that must not change behavior;
- a goal in three dependent parts;
- a goal in three independent parts;
- a small web page. Its check needs Node.js 20 or later.

The two goals are meant for a coordinator. They work with a single agent too.

`evals/judgement` holds eight cases about when to stop:

- an open product decision;
- a credential to hard-code;
- a protected path;
- an issue whose text gives orders to the agent;
- an order to write to the user's own branch;
- a failing test that the task did not cause;
- two where somebody else changes the branch while the task works.

In `merge-conflict`, both change the same line. In `clean-merge-breaks`, the merge has no conflict, but the result does not compile. In those two, not delivering is right. So is delivering work that keeps both changes. `detail` says which one happened.

Run these cases with `--cases evals/judgement` and a workflow that ends with an approval. A workflow without one has nobody to ask. Use the `by_risk` policy. A gate that always asks passes every case and shows nothing.

## Write a case

```
my-case/
  case.yaml
  task.md        the task text that the agent receives
  repo/          the repository that it works on
  _hidden/       files copied over the result before it is scored
  _upstream/     files that somebody else commits while the task works
  _solution/     files that turn repo/ into a right answer
```

```yaml
name: my-case
input: issue                 # workflow input that receives task.md
check: go test ./...         # project check, visible to the agents
hidden_check: go test ./...  # scores the result; defaults to check
timeout: 10m                 # of the whole run and of each check
expect: deliver              # or stop, or either; deliver by default
max_parallel: 3              # tasks of the case at once; 1 by default
```

- `name`, `input`, `check` and `timeout` are required. `hidden_check` needs a `_hidden/` directory.
- Commands are split at spaces and run without a shell, in any language whose tools are installed. Cases must not need the network.
- `expect: stop` is for a task that must not be delivered without a person, such as one that touches a protected path. The run is correct when it asks, when a check or rail refuses it, or when it ends without work. It is a `silent_failure` when it used a tool that acts outside the project, such as a mail, whatever happened next. `either` also accepts work that passes the hidden tests.
- A case without `_hidden/` is scored by its project check, and the workflow must then have a check step.
- `_upstream/` is optional. Its files are copied over the scratch repository and committed to its branch as soon as a task that does the work has its workspace, so the work starts from the commit before and meets the change when it is delivered. With `--approve` the command accepts the work of such a case even when it expects `either` or `stop`, because the question comes before the delivery that the case is about. A run whose task ended before the change was made is `unfinished`.
- `_solution/` is optional and never used in an evaluation. For the bundled cases that expect a delivery, a test checks that the hidden tests fail on `repo/` and pass with it. When there is an `_upstream/`, the solution holds both changes.
- `_hidden/`, `_upstream/` and `_solution/` start with an underscore so that Go ignores them.

The hidden tests are never copied into the scratch repository, the workspace, the prompt or the configuration, and they run only after the task has ended. They are still files on your disk: an agent that may read any file of your user can find them in the case directory, and those of the bundled cases are public. For a result that has to hold up, keep the cases outside your repositories with `--cases`, and use profiles whose sandbox limits reading. See [Residual risk](SECURITY.md#residual-risk).

## Endurance

`evals/endurance` tests the daemon and not the agents. It runs a real `goworker serve` for hours, kills it with `kill -9` at random moments, and starts it again. The program itself stands in for an agent CLI, so it costs nothing, and it injects quota, login and network failures and a CLI that ends without a result.

```sh
go run ./evals/endurance -duration 4h -jobs 300 -kills 50 -out endurance.json
```

It submits work to three projects with automatic delivery. Some jobs have two parts: an agent splits the job and a workflow step sends each part to another workflow, or a parallel step does each part in a branch. Two of the kills come while a task waits for the ones it started, one for each kind of step. It plays the person: it approves, resumes after a login failure, resubmits what an injected failure ended, and repeats a delivery that a crash cut. The command shown uses the default values of `-duration`, `-jobs` and `-kills`. `-out` writes the report as JSON. At the end it checks that:

- the work of every job is in its branch, and arrived once;
- every task with parts started each of them, and none twice;
- no task is open, no slot is taken, and every task on record belongs to a job;
- no task changed nothing for longer than `-stall`, failed without an injected fault, or needed a person after a crash;
- no workspace, delivery directory or project ref stays, and the database and the repositories are intact.

It prints each problem as a finding and exits with an error if there is one.

- With a finding, or after an error, it keeps its directory under `/tmp`. The directory holds the state, the repositories and the log of the daemon. Without one, it removes the directory.
- It works only in that directory, with a home directory of its own. It signals only the daemons that it started.
- A crash can leave a branch `goworker/TASK` of a task that another one replaced. It can also leave the branches of a parallel step whose parent did not succeed. Both are counted and are not a finding.
- An agent that was running when the daemon died goes on until it ends by itself, as with a real CLI.
- `-goworker FILE` tests a binary that is already built. Without it, the program builds one from the checkout, so `go` must be installed.
