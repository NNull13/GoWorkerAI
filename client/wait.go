package client

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

// WaitUntil is the condition that ends a wait.
type WaitUntil string

// Wait conditions.
const (
	// WaitTerminal ends when a task succeeded, failed, was cancelled,
	// interrupted or rejected.
	WaitTerminal WaitUntil = "terminal"
	// WaitAttention also ends when a task, or one that it launched, waits for a
	// person.
	WaitAttention WaitUntil = "attention"
)

// Valid reports whether u names a wait condition.
func (u WaitUntil) Valid() bool { return u == WaitTerminal || u == WaitAttention }

// WaitOptions says what [Client.WaitTasks] waits for.
type WaitOptions struct {
	Until WaitUntil
	// Any ends the wait when one task meets Until instead of every task.
	Any bool
	// Timeout bounds the wait; zero waits until the context ends.
	Timeout time.Duration
}

// TaskWait is where one waited task stands.
type TaskWait struct {
	ID     string     `json:"id"`
	Status TaskStatus `json:"status"`
	Reason string     `json:"reason,omitempty"`
	// AnswerNeeded is the question that the task AnswerTask waits on: this one,
	// or one that it launched. Only a wait for attention sets them.
	AnswerNeeded *AgentQuestion `json:"answer_needed,omitempty"`
	AnswerTask   string         `json:"answer_task,omitempty"`
	NextActions  []string       `json:"next_actions,omitempty"`
}

// take gives the wait what its inbox item asks for.
func (w *TaskWait) take(item InboxItem) {
	w.NextActions = item.NextActions
	if item.AnswerNeeded != nil {
		w.AnswerNeeded, w.AnswerTask = item.AnswerNeeded, item.TaskID
	}
}

// Terminal reports whether a task in status s never runs again.
func (s TaskStatus) Terminal() bool {
	switch s {
	case TaskSucceeded, TaskFailed, TaskCancelled, TaskInterrupted, TaskRejected:
		return true
	}
	return false
}

// NeedsPerson reports whether the item waits for a person: an approval, or a
// pause with no resume time. The daemon puts such pauses first in the inbox;
// a pause that resumes by itself, like a spent quota, does not wait.
func (i InboxItem) NeedsPerson() bool {
	return i.Kind == InboxApproval || i.Kind == InboxPaused && i.ResumeAt == nil
}

// WaitTasks blocks until the tasks meet opts.Until (every one, or one with
// opts.Any) and returns where each stands, in the order of ids. When the
// timeout passes first it returns the last state it read with timedOut set.
// It follows each task's event feed and reads the task after taking the feed
// cursor, so a change in between is never missed. A task that does not exist
// ends the wait with its error.
func (c *Client) WaitTasks(ctx context.Context, ids []string, opts WaitOptions) (waits []TaskWait, timedOut bool, err error) {
	if slices.Contains(ids, "") {
		return nil, false, ErrInvalidID
	}
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	if opts.Timeout > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(runCtx, opts.Timeout)
		defer cancel()
	}
	waits = make([]TaskWait, len(ids))
	met := make([]bool, len(ids))
	after := make([]int64, len(ids))
	// The first read of every task is sequential, so a task that does not
	// exist ends the wait the same way whatever the other tasks do.
	for i, id := range ids {
		waits[i].ID = id
		if after[i], met[i], err = c.startWait(runCtx, opts.Until, &waits[i]); err != nil {
			switch {
			case ctx.Err() != nil:
				return waits, false, ctx.Err()
			case runCtx.Err() != nil:
				return waits, true, nil
			}
			return waits, false, err
		}
	}
	if done(met, opts.Any) {
		return waits, false, nil
	}
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		failure error
	)
	for i := range ids {
		if met[i] {
			continue
		}
		wg.Go(func() {
			var waitErr error
			met[i], waitErr = c.followTask(runCtx, opts.Until, &waits[i], after[i])
			if waitErr != nil && runCtx.Err() == nil {
				mu.Lock()
				failure = errors.Join(failure, waitErr)
				mu.Unlock()
			}
			if waitErr != nil || met[i] && opts.Any {
				stop()
			}
		})
	}
	wg.Wait()
	switch {
	case ctx.Err() != nil:
		return waits, false, ctx.Err()
	case failure != nil:
		return waits, false, failure
	}
	return waits, !done(met, opts.Any), nil
}

// done reports whether the tasks that met the condition are enough.
func done(met []bool, anyTask bool) bool {
	if anyTask {
		return slices.Contains(met, true)
	}
	return !slices.Contains(met, false)
}

// startWait moves to the end of the task's feed, then reads the task, so every
// later change wakes the long poll. It returns the feed cursor.
func (c *Client) startWait(ctx context.Context, until WaitUntil, wait *TaskWait) (after int64, met bool, err error) {
	for {
		page, err := c.Events(ctx, after, EventsOptions{Task: wait.ID, Limit: 1000})
		if err != nil {
			return 0, false, err
		}
		if len(page.Events) == 0 {
			break
		}
		after = page.Next
	}
	met, err = c.readWait(ctx, until, wait)
	return after, met, err
}

// followTask long polls the task's feed until it meets until, keeping its last
// state in wait. While the task waits for those that it launched, attention can
// come from any of them, so it follows the feed of every task.
func (c *Client) followTask(ctx context.Context, until WaitUntil, wait *TaskWait, after int64) (bool, error) {
	for {
		opts := EventsOptions{Task: wait.ID, Wait: 30 * time.Second}
		tree := until == WaitAttention && wait.Status == TaskWaiting
		if tree {
			opts.Task, opts.Limit = "", 1000
		}
		page, err := c.Events(ctx, after, opts)
		if err != nil {
			return false, err
		}
		after = page.Next
		if tree && !slices.ContainsFunc(page.Events, func(event Event) bool { return changesTree(event, wait.ID) }) {
			continue
		}
		met, err := c.readWait(ctx, until, wait)
		if err != nil || met {
			return met, err
		}
	}
}

// changesTree reports whether event can end a wait for attention on the task id,
// which waits for the tasks that it launched.
func changesTree(event Event, id string) bool {
	return event.TaskID != nil && *event.TaskID == id || event.Kind == string(TaskAwaitingApproval) || event.Kind == string(TaskPaused)
}

// readWait reads the task and its inbox item. Only a task that could meet the
// condition costs an inbox read.
func (c *Client) readWait(ctx context.Context, until WaitUntil, wait *TaskWait) (bool, error) {
	task, err := c.GetTask(ctx, wait.ID)
	if err != nil {
		return false, err
	}
	wait.Status, wait.Reason, wait.NextActions, wait.AnswerNeeded, wait.AnswerTask = task.Status, task.Reason, nil, nil, ""
	maybeAttention := until == WaitAttention && (task.Status == TaskAwaitingApproval || task.Status == TaskPaused || task.Status == TaskWaiting)
	if !task.Status.Terminal() && !maybeAttention {
		return false, nil
	}
	inbox, err := c.Inbox(ctx)
	if err != nil {
		return false, err
	}
	if task.Status == TaskWaiting {
		return c.childNeedsPerson(ctx, inbox, wait)
	}
	i := slices.IndexFunc(inbox.Items, func(item InboxItem) bool { return item.TaskID == wait.ID })
	met := task.Status.Terminal() || i >= 0 && inbox.Items[i].NeedsPerson()
	if met && i >= 0 {
		wait.take(inbox.Items[i])
	}
	return met, nil
}

// childNeedsPerson looks in the inbox for a task below the waited one that waits
// for a person, and gives the wait its commands.
func (c *Client) childNeedsPerson(ctx context.Context, inbox Inbox, wait *TaskWait) (bool, error) {
	for _, item := range inbox.Items {
		if !item.NeedsPerson() {
			continue
		}
		for id := item.TaskID; id != ""; {
			task, err := c.GetTask(ctx, id)
			if err != nil {
				return false, err
			}
			if task.ParentID == wait.ID {
				wait.Reason = "task " + item.TaskID + " needs a person"
				if item.AnswerNeeded != nil {
					wait.Reason = "task " + item.TaskID + " needs an answer"
				}
				wait.take(item)
				return true, nil
			}
			id = task.ParentID
		}
	}
	return false, nil
}
