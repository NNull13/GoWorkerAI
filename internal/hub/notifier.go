package hub

import (
	"context"
	"sync"
)

type notifier struct {
	wake chan struct{}
	mu   sync.Mutex
	id   string
	stop context.CancelFunc
}

func (n *notifier) signal() {
	select {
	case n.wake <- struct{}{}:
	default:
	}
}

func (n *notifier) start(id string, stop context.CancelFunc) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.id, n.stop = id, stop
}

func (n *notifier) clear() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.id, n.stop = "", nil
}

func (n *notifier) stopTask(id string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.id == id && n.stop != nil {
		n.stop()
	}
}
