# Example workflows

Four example workflows. Each file is a complete manifest that passes `goworker config validate`. `goworker init` writes the first three into a manifest for your own repository, so most people never copy these files by hand. To begin with real agents, use a [ready-made team](../README.md#ready-made-teams) instead.

| File | Workflow | Inputs | Steps |
| --- | --- | --- | --- |
| [fix-issue.yaml](fix-issue.yaml) | `fix-issue` | `issue` | agent, project check, approval |
| [write-tests.yaml](write-tests.yaml) | `write-tests` | `target` | agent, project check, approval |
| [review-only.yaml](review-only.yaml) | `review-only` | `focus` | read-only agent, approval |
| [check-invoice.yaml](check-invoice.yaml) | `check-invoice` | `invoice` | read-only agent, [decision](../docs/CONFIGURATION.md#decisions), approval |

To try one:

1. Copy it and replace `/absolute/path/to/project` with a Git repository that has a commit. Replace the `check.argv` command with your test command.
2. Run `goworker config validate FILE`, start `goworker serve`, then `goworker config apply FILE`.
3. Submit, for example: `echo '{"issue": "Describe the bug."}' | goworker submit fix-issue --project app --input -`.

Every workflow uses the credential-free `fake` profile. Each file carries a commented `codex` profile. To run a real agent, uncomment it and change `profile: fake` to `profile: codex`. The fake agent edits no files, so the steps that edit set `allow_empty: true`; remove it once a real agent makes the changes. Approval gates are unchanged: nothing is accepted until you run `goworker approve TASK`.

See [Configuration](../docs/CONFIGURATION.md) for every field.
