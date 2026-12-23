# Go control socket client

Import `github.com/NNull13/GoWorkerAI/v2/client` to call a running GoWorkerAI daemon from Go. The client is safe for concurrent use and uses only the Go standard library.

Create a client with the Unix socket path of the daemon, typically `STATE_DIR/hub.sock`. Reuse it across requests.

- `client.DefaultStateDir` returns the default state directory: `GOWORKER_STATE_DIR`, or else `goworker` in the user config directory.
- `client.SocketPath` maps a state directory to its socket.
- Every request sends the operator token. The client reads it from `client.OperatorTokenPath`, the `operator.token` file next to the socket, on each request. Without that file, the daemon refuses the request with `OPERATOR_TOKEN_REQUIRED`.
- `client.NewWithTokenFile` reads another token file, such as the file that `CreateToken` wrote for an agent. It never falls back to the operator token. `WhoAmI` says what the token allows.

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

Use `errors.As` with `*client.APIError` to read the HTTP status, the error code and the message of the daemon. An `APIError` target passed to `errors.Is` can match by status, by code or by both. A `*client.TransportError` wraps a failure to get a response. Context cancellation and deadline errors stay visible to `errors.Is`.

The package covers the routes in the [control socket API](../docs/API.md).

- Request methods enforce the JSON size limits of the daemon.
- The client reads response bodies of up to 8 MiB.
- Requests time out after 12 seconds. They also honor an earlier context deadline.

`Events` reads pages from the durable event feed of the daemon. After it processes a page, pass the `Next` cursor of the page to the next call. `EventsOptions` sets the task filter, the page size and the long-poll wait. The wait is capped at 60 seconds. The timeout of the call is the wait plus five seconds, and never less than the usual 12 seconds.

`Hub` returns the current pause, the active tasks, the queue size and the configuration revision.
