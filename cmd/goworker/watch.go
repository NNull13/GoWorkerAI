package main

import (
	"context"
	"time"

	"github.com/NNull13/GoWorkerAI/client"
)

func watch(ctx context.Context, c *client.Client, id string) error {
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
			if err := printJSON(event); err != nil {
				return err
			}
			switch client.TaskStatus(event.Kind) {
			case client.TaskSucceeded, client.TaskFailed, client.TaskCancelled, client.TaskInterrupted:
				task, err := c.GetTask(ctx, id)
				if err != nil {
					return err
				}
				if task.Status != client.TaskFailed {
					printDelivery(ctx, c, task)
				}
				return watchResult(task)
			}
		}
		after = page.Next
	}
}

func watchResult(task client.Task) error {
	switch task.Status {
	case client.TaskFailed:
		return exitError{10, task.Reason}
	case client.TaskCancelled:
		return exitError{11, task.Reason}
	case client.TaskInterrupted:
		return exitError{12, task.Reason}
	default:
		return nil
	}
}
