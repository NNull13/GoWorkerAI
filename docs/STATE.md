# Durable task state

The run store uses SQLite for configuration revisions, task admission, attempts, approval decisions, and audit events. The daemon is the only application component that requests state changes. It owns a private directory and an exclusive process lock. SQLite additionally enforces one active task across connections.

- A publication compares the expected revision and activates an immutable snapshot in one transaction.
- Admission records the revision, a FIFO sequence, and the normalized request signature. A local idempotency key can recover an accepted task even after the configuration changes.
- The active slot includes running, cancelling, awaiting approval, and ready-to-resume tasks. A decision can release or preserve that slot. An attempt ID fences stale writes.
- An approval closes the running attempt and persists the exact subject digest. An approved task becomes ready and resumes under a new attempt. A rejection, cancellation, or expiry is recorded durably.
- Recovery interrupts requests that lost a running process and pauses the queue. An operator must reconcile possible orphan processes and workspaces before resuming. Pending approvals survive a restart.

State transitions and their events commit together. Raw transcripts and diffs belong in private, bounded files. The audit stream contains references and state, and has no application operation for rewriting prior events. The store tests cover concurrent admission, FIFO, stale attempts, expiry, cancellation, and rollback on an audit-write failure.
