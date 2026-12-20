# Durable task state

The run store uses SQLite for configuration revisions, task admission, attempts, approval decisions, and audit events. The daemon is the only application component that requests state changes. It owns a private directory and an exclusive process lock. SQLite additionally enforces one active task across connections.

- A publication compares the expected revision and activates an immutable snapshot in one transaction.
- Admission records the revision, a FIFO sequence, and the normalized request signature. A local idempotency key can recover an accepted task even after the configuration changes.
- The active slot includes running, cancelling, awaiting approval, and ready-to-resume tasks. A decision can release or preserve that slot. An attempt ID fences stale writes while running or cancelling.
- An approval closes the running attempt and persists the exact subject digest. An approved task becomes ready and resumes under a new attempt. A rejection, cancellation, or expiry is recorded durably.
- After a workflow completes, the daemon creates a local `goworker/<task_id>` branch from the workspace changes before removing the worktree. The branch and commit ID are recorded with the final task status. An unchanged workspace succeeds with the reason `no changes to deliver`. A delivery failure interrupts the task and keeps its worktree for recovery.
- Recovery marks an orphaned running or cancelling attempt as interrupted and pauses the queue. An uncertain termination or cleanup can also leave a task interrupted. The operator reconciles possible orphan processes and workspaces before resuming. Pending approvals survive a restart.

Task transitions and their events commit together. Raw transcripts and diffs are stored in private, bounded files. Diff evidence capture is limited to 4 MiB. A step whose workspace diff exceeds it fails the task with a `capture workspace` error that mentions the capture limit. The daemon never stores or approves truncated evidence. A step completion event can include a bounded output excerpt alongside artifact paths. The API provides read access to existing task events. The store tests cover concurrent admission, FIFO, stale attempts, expiry, cancellation, and rollback on an audit-write failure.

Check failures and fix attempts publish `check_failed`, `fix_attempt_started`, and `fix_attempt_completed` events under the active task attempt. These observations leave the step cursor at the check until a successful check records its usual `step_completed` event. Retries have separate transcripts and diffs. An approval that reviews a retried pair binds the evidence for each run in execution order.
