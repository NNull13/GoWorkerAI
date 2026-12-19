# Control socket API

The contract between the daemon and its clients: the `goworker` CLI, and other local clients. Clients depend on this document, never on daemon internals.

- **Transport:** HTTP/1.1 over the Unix socket `STATE_DIR/hub.sock`, mode 0600. There is no TCP listener. Any host name works in the URL; clients use `http://local`.
- **Trust:** only the local operator, the user who owns the state directory, can connect.
- **Encoding:** JSON request and response bodies. Unknown request fields are rejected.
- **Version:** v1. A breaking change needs a new path prefix or a new ADR.


## Errors

Every non-200 response has this body:

```json
{"code": "REVISION_CONFLICT", "message": "human-readable detail"}
```

| HTTP | Meaning | CLI exit code |
| --- | --- | --- |
| 400 | Invalid request, configuration, or inputs | 2 |
| 404 | Not found | 3 |
| 409 | Conflict: revision, idempotency key, state, or stale hash | 4 |
| 403 | Reserved: denied by policy. Not returned yet. | 6 |
| 500 | Internal error | 1 |

Codes in use: `CONFIG_INVALID`, `EXPECT_REQUIRED`, `REVISION_CONFLICT`, `AUTHORITY_CONFIRMATION`, `NO_ACTIVE_CONFIG`, `INPUT_INVALID`, `IDEMPOTENCY_CONFLICT`, `REASON_REQUIRED`, `EVIDENCE_CHANGED`, `POLICY_CHANGED`, `INVALID_REQUEST`, `NOT_FOUND`, `CONFLICT`, `INTERNAL`.

## Resources

```text
Task      {id, seq, revision, workflow, project, inputs, status, step, attempt_id?, reason?, deduplicated}
Approval  {id, task_id, attempt_id, step, hash, subject, state, expires}
Revision  {id, data, ...}
Event     {seq, kind, step, data, at}
```


Task `status`: `queued`, `running`, `cancelling`, `awaiting_approval`, `ready`, `succeeded`, `failed`, `cancelled`, `interrupted`. Approval `state`: `pending`, `approved`, `rejected`, `expired`, `cancelled`, `superseded`.

## Endpoints

| Method and path | Purpose | Status |
| --- | --- | --- |
| `GET /config` | Active revision. 404 when none. | Implemented |
| `POST /config` | Publish `{expected, config, confirm}`. | Implemented |
| `GET /tasks` | All tasks in `seq` order. | Implemented |
| `POST /tasks` | Submit `{workflow, project, inputs, key?}`. Replies after commit. | Implemented |
| `GET /tasks/{id}` | One task. | Implemented |
| `GET /tasks/{id}/events` | Events of one task, in order. | Implemented |
| `POST /tasks/{id}/cancel` | Request cancellation. | Implemented |
| `GET /approvals` | Pending approvals. | Implemented |
| `GET /approvals/{id}` | One approval with its subject. | Implemented |
| `POST /approvals/{id}` | Decide `{approve, hash, reason?}`. `hash` is the full subject hash. | Implemented |
| `POST /resume` | Unpause the hub after recovery. | Implemented |
