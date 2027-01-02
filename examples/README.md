# Example workflows

Nine example manifests. Each file is a complete manifest that passes `goworker config validate`. `goworker init` writes the first three into a manifest for your own repository, and `goworker workflows add NAME --template TEMPLATE` adds any of them to your team, so most people never copy these files by hand. To begin with real agents, use a [ready-made team](../README.md#ready-made-teams) instead.

| File | Workflow | Inputs | Steps |
| --- | --- | --- | --- |
| [fix-issue.yaml](fix-issue.yaml) | `fix-issue` | `issue` | agent, project check, approval |
| [write-tests.yaml](write-tests.yaml) | `write-tests` | `target` | agent, project check, approval |
| [review-only.yaml](review-only.yaml) | `review-only` | `focus` | read-only agent, approval |
| [check-invoice.yaml](check-invoice.yaml) | `check-invoice` | `invoice` | read-only agent, [decision](../docs/CONFIGURATION.md#decisions), approval |
| [split-task.yaml](split-task.yaml) | `split-task` | `task` | read-only agent, [workflow send](../docs/CONFIGURATION.md#sending-work-to-another-workflow), read-only child workflow |
| [parallel-review.yaml](parallel-review.yaml) | `parallel-review` | `task` | two read-only branches, approval |
| [make-and-review.yaml](make-and-review.yaml) | `make-and-review` | `task` | agent, read-only review that can [send the work back](../docs/CONFIGURATION.md#review-rounds), approval |
| [review-pr.yaml](review-pr.yaml) | `review-pr` | `pull_request`, `summary` | read-only agent on the changes of a pull request, approval |
| [answer-mail.yaml](answer-mail.yaml) | `answer-mail` | `mail` | read-only agent, [decision](../docs/CONFIGURATION.md#decisions), approval |

To try one:

1. Copy it and replace `/absolute/path/to/project` with a Git repository that has a commit. If it has a check step, replace the `check.argv` command with your test command.
2. Run `goworker config validate FILE`, start `goworker serve`, then `goworker config apply FILE`.
3. Submit, for example: `echo '{"issue": "Describe the bug."}' | goworker submit fix-issue --project app --input -`.

To try the workflow send, submit `split-task` with `{"task":"Inspect the project layout."}`. The simulated agent returns a one-item list, and the parent waits for that child to finish.

Every workflow uses the credential-free `fake` profile. The first six files carry a commented `codex` profile. To run a real agent, uncomment it and change `profile: fake` to `profile: codex`. The fake agent edits no files, so the steps that edit set `allow_empty: true`; remove it once a real agent makes the changes. When an approval gate is pending, run `goworker approve TASK` to accept the work.

See [Configuration](../docs/CONFIGURATION.md) for every field.
