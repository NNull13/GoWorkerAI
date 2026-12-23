# Go control socket client

Import `github.com/NNull13/GoWorkerAI/v2/client` to call a running GoWorkerAI daemon from Go. Create
a client with the daemon's Unix socket path, typically `STATE_DIR/hub.sock`,
and reuse it across requests. `client.DefaultStateDir` returns the default state directory (`GOWORKER_STATE_DIR`, else `goworker` in the user config directory) and `client.SocketPath` maps a state directory to its socket. Requests that change state send the operator token from `client.OperatorTokenPath`, the `operator.token` file next to the socket, which the client reads on each such request; without that file the daemon refuses them with `OPERATOR_TOKEN_REQUIRED`. `client.NewWithTokenFile` uses another token file, such as one that `CreateToken` returned for an agent, and `WhoAmI` says what the token allows. The client is safe for concurrent use and uses
only the Go standard library.

```go
package operator

import (
	"context"
	"errors"
	"net/http"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

func inspectTask(ctx context.Context, c *client.Client, id string) (client.TaskStatus, error) {
	task, err := c.GetTask(ctx, id)
	if errors.Is(err, &client.APIError{StatusCode: http.StatusNotFound}) {
		return "", nil
	}
	return task.Status, err
}
```

Use `errors.As` with `*client.APIError` to inspect the daemon's HTTP status,
error code, and message. An `APIError` target passed to `errors.Is` can match by
status, code, or both. A `*client.TransportError` wraps failures to obtain a
response. Context cancellation and deadline errors remain accessible through
`errors.Is`.

The package covers the routes in the [control socket API](../docs/API.md).
Request methods enforce the daemon's JSON size limits. The client accepts
response bodies of up to 8 MiB. Requests have a 12-second timeout and honor
earlier context deadlines.

`Events` reads pages from the daemon's durable event feed. After processing a page,
pass its `Next` cursor to the next call. `EventsOptions` controls the task filter,
page size, and long-poll wait. The timeout for this call allows up to five seconds
beyond the requested server wait, which is capped at 60 seconds. `Hub` returns the
current pause, active task, queue size, and configuration revision.
