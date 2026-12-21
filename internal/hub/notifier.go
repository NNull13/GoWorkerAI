package hub

import (
	"context"
	"sync"
)

type notifier struct {
	wake    chan struct{}
	mu      sync.Mutex
	workers map[string]workerCancellation
}

func (n *notifier) signal() {
	select {
	case n.wake <- struct{}{}:
	default:
	}
}

type workerCancellation struct {
	attempt string
	stop    context.CancelFunc
}

func (n *notifier) start(id, attempt string, stop context.CancelFunc) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.workers == nil {
		n.workers = make(map[string]workerCancellation)
	}
	n.workers[id] = workerCancellation{attempt: attempt, stop: stop}
}

func (n *notifier) clear(id, attempt string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.workers[id].attempt == attempt {
		delete(n.workers, id)
	}
}

func (n *notifier) stopTask(id string) {
	n.mu.Lock()
	worker := n.workers[id]
	n.mu.Unlock()
	if worker.stop != nil {
		worker.stop()
	}
}
