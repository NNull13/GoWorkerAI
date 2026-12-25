// Package signals wakes who waits: the dispatcher when there is work, a worker when
// its task is cancelled and the open event streams when something is stored.
package signals

import (
	"context"
	"sync"
)

// Notifier tells the dispatcher that something changed and stops the worker of a
// task.
type Notifier struct {
	Wake    chan struct{}
	mu      sync.Mutex
	workers map[string]workerCancellation
}

// NewNotifier returns a Notifier that keeps one signal until it is read.
func NewNotifier() *Notifier { return &Notifier{Wake: make(chan struct{}, 1)} }

// Signal wakes the dispatcher.
func (n *Notifier) Signal() {
	select {
	case n.Wake <- struct{}{}:
	default:
	}
}

type workerCancellation struct {
	attempt string
	stop    context.CancelFunc
}

// Start keeps how to stop the worker of an attempt.
func (n *Notifier) Start(id, attempt string, stop context.CancelFunc) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.workers == nil {
		n.workers = make(map[string]workerCancellation)
	}
	n.workers[id] = workerCancellation{attempt: attempt, stop: stop}
}

// Clear forgets the worker of an attempt that ended.
func (n *Notifier) Clear(id, attempt string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.workers[id].attempt == attempt {
		delete(n.workers, id)
	}
}

// StopTask stops the worker of a task, if it has one.
func (n *Notifier) StopTask(id string) {
	n.mu.Lock()
	worker := n.workers[id]
	n.mu.Unlock()
	if worker.stop != nil {
		worker.stop()
	}
}
