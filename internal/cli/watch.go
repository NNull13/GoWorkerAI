package cli

import (
	"context"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
)

func watch(ctx context.Context, adapters manifest.Adapters, c *client.Client, id string) error {
	if id == "" {
		return client.ErrInvalidID
	}
	var after int64
	for {
		page, err := c.Events(ctx, after, client.EventsOptions{Task: id, Wait: 30 * time.Second})
		if err != nil {
			return err
		}
		for _, event := range page.Events {
			if err := say(ctx, event, eventLine(event, time.TimeOnly)); err != nil {
				return err
			}
			switch client.TaskStatus(event.Kind) {
			case client.TaskSucceeded, client.TaskFailed, client.TaskRejected, client.TaskCancelled, client.TaskInterrupted:
				task, err := c.GetTask(ctx, id)
				if err != nil {
					return err
				}
				if task.Status != client.TaskFailed && task.Status != client.TaskRejected {
					printDelivery(ctx, adapters, c, task)
				}
				return WatchResult(task)
			}
		}
		after = page.Next
	}
}

// WatchResult maps a terminal task status to the watch exit code error. The
// reason may hold agent text, so all but its line breaks is escaped.
func WatchResult(task client.Task) error {
	switch task.Status {
	case client.TaskFailed:
		return ExitError{Code: 10, Message: lines(task.Reason)}
	case client.TaskRejected:
		return ExitError{Code: 13, Message: lines(task.Reason)}
	case client.TaskCancelled:
		return ExitError{Code: 11, Message: lines(task.Reason)}
	case client.TaskInterrupted:
		return ExitError{Code: 12, Message: lines(task.Reason)}
	default:
		return nil
	}
}
