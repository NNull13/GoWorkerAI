# Workflow evaluation

Run `goworker eval list` from the checkout to see the bundled cases. Start the daemon and publish a configuration containing the workflow and profiles to evaluate. The workflow must contain a check step and no approval steps. Its inputs must accept each case's task text. The selected profile replaces the profile on every agent step.

```sh
goworker --state-dir DIR eval run WORKFLOW --profile PROFILE_A --out results-a.jsonl
goworker --state-dir DIR eval run WORKFLOW --profile PROFILE_B --out results-b.jsonl
```

Use `--cases DIR` to select another case directory. Each case is copied into a scratch repository under the state directory and committed with a fixed local Git identity. The command temporarily publishes a configuration revision adding each scratch project, submits tasks to the running daemon, and restores the original configuration using revision checks. Avoid publishing other configuration changes while an evaluation is running. If restoration conflicts, the command reports the error and the operator must restore the intended configuration. A timed-out case is cancelled and its scratch directory is retained for inspection.

The table reports whether the check passed, retry attempts, token counts, cost in millionths of a US dollar, and elapsed milliseconds. Each case is appended as one JSON object to the output file, which defaults to `evals/results.jsonl` under the state directory and is restricted to mode 0600. Unknown token or cost values are null. Totals are null if any case has an unknown value. The fake profile does not edit files, so it is useful for exercising the harness rather than measuring fixes.

To add a case, create a directory containing `repo/`, `task.md`, and `case.yaml`. The repository must be a self-contained Go module with a failing test and no network dependencies. Set `name`, `workflow` (the workflow input name for the task text), `check: go test ./...`, and `timeout` (a Go duration) in the YAML file. The timeout bounds both the check and the case's wait for the daemon.

`eval run` temporarily publishes a configuration that adds the scratch case repositories, then restores the original one. A publication can hold admitted tasks for a repin, so the command refuses to start while any task is queued, running, waiting for approval or a usage limit, or interrupted and not reconciled.
