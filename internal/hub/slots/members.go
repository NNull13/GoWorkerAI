// Package slots limits how much runs at once: tasks per team member and commands
// per project.
package slots

import (
	"context"
	"fmt"
	"slices"
	"sync"
)

// Members grants places on team members to tasks that reach a role step.
// A member runs at most its max_parallel tasks at once. Waiting tasks are
// served in admission order (task Seq), so a fresh queue that tasks rejoin in
// any order after a restart serves them in the same order as before. The
// queue lives in memory: a waiting task keeps its dispatch slot and project
// reservation, and the zero value is ready to use.
type Members struct {
	mu      sync.Mutex
	running map[string][]string // member name -> task IDs holding a place, in grant order
	waiters []*request          // sorted by seq
}

// Candidate is a member a waiter may run on, with that member's limit in
// the waiter's own configuration revision.
type Candidate struct {
	Name  string
	Limit int
}

// request is a task that waits for a place.
type request struct {
	seq        int64
	task       string
	role       string
	candidates []Candidate
	granted    chan string
}

// Acquire blocks until one of candidates has a free place for the task, then
// returns that member. queued runs once, outside the lock, with the task's
// one-based position among waiters for the same role when the task has to
// wait; an error from it abandons the wait. Cancelling ctx removes the waiter.
func (q *Members) Acquire(ctx context.Context, seq int64, task, role string, candidates []Candidate, queued func(position int) error) (string, error) {
	if len(candidates) == 0 {
		return "", fmt.Errorf("no team member of role %q can run this step", role)
	}
	waiter := &request{seq: seq, task: task, role: role, candidates: candidates, granted: make(chan string, 1)}
	q.mu.Lock()
	at := slices.IndexFunc(q.waiters, func(w *request) bool { return w.seq > seq })
	if at < 0 {
		at = len(q.waiters)
	}
	q.waiters = slices.Insert(q.waiters, at, waiter)
	q.dispatchLocked()
	position := 0
	if len(waiter.granted) == 0 {
		for _, other := range q.waiters {
			if other.role == role {
				position++
			}
			if other == waiter {
				break
			}
		}
	}
	q.mu.Unlock()
	if position > 0 && queued != nil {
		if err := queued(position); err != nil {
			q.abandon(waiter)
			return "", err
		}
	}
	select {
	case member := <-waiter.granted:
		return member, nil
	case <-ctx.Done():
		q.abandon(waiter)
		return "", ctx.Err()
	}
}

// abandon removes a waiter, returning a place granted concurrently.
func (q *Members) abandon(waiter *request) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.waiters = slices.DeleteFunc(q.waiters, func(w *request) bool { return w == waiter })
	select {
	case member := <-waiter.granted:
		q.releaseLocked(member, waiter.task)
	default:
	}
}

// Release frees the task's place on member and serves the next waiters.
func (q *Members) Release(member, task string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.releaseLocked(member, task)
}

func (q *Members) releaseLocked(member, task string) {
	held := q.running[member]
	if i := slices.Index(held, task); i >= 0 {
		q.running[member] = slices.Delete(held, i, i+1)
	}
	if len(q.running[member]) == 0 {
		delete(q.running, member)
	}
	q.dispatchLocked()
}

// dispatchLocked grants free places to waiters in Seq order. A waiter gets the
// free candidate with the lowest load, then the first name.
func (q *Members) dispatchLocked() {
	for i := 0; i < len(q.waiters); {
		waiter := q.waiters[i]
		best := ""
		for _, candidate := range waiter.candidates {
			load := len(q.running[candidate.Name])
			if load >= max(1, candidate.Limit) {
				continue
			}
			if best == "" || load < len(q.running[best]) || (load == len(q.running[best]) && candidate.Name < best) {
				best = candidate.Name
			}
		}
		if best == "" {
			i++
			continue
		}
		if q.running == nil {
			q.running = make(map[string][]string)
		}
		q.running[best] = append(q.running[best], waiter.task)
		waiter.granted <- best
		q.waiters = slices.Delete(q.waiters, i, i+1)
	}
}

// Load lists the tasks that hold or wait for a place on one member.
type Load struct {
	Running []string
	// Queued lists waiting tasks in service order. A task that may run on any
	// member of its role is listed under each member it may run on.
	Queued []string
}

// Load returns the tasks of every member that has some, by member name.
func (q *Members) Load() map[string]Load {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make(map[string]Load)
	for member, held := range q.running {
		load := out[member]
		load.Running = slices.Clone(held)
		out[member] = load
	}
	for _, waiter := range q.waiters {
		for _, candidate := range waiter.candidates {
			load := out[candidate.Name]
			load.Queued = append(load.Queued, waiter.task)
			out[candidate.Name] = load
		}
	}
	return out
}
