package slots

import (
	"context"
	"sync"
)

// Pool limits how many tasks of a project run its check command at once.
// The zero value is ready to use. A slot set is keyed by project and limit, so a
// revision that changes check.max_parallel starts a fresh set while checks that
// began under the old one finish against it.
type Pool struct {
	mu    sync.Mutex
	slots map[poolKey]chan struct{}
}

type poolKey struct {
	project string
	limit   int
}

func (c *Pool) channel(project string, limit int) chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := poolKey{project, limit}
	if c.slots[key] == nil {
		if c.slots == nil {
			c.slots = make(map[poolKey]chan struct{})
		}
		c.slots[key] = make(chan struct{}, limit)
	}
	return c.slots[key]
}

// Acquire blocks until the project has a free check slot and returns its release
// function. queued runs once, only when the caller has to wait; an error from it
// abandons the wait. Cancelling ctx stops the wait.
func (c *Pool) Acquire(ctx context.Context, project string, limit int, queued func() error) (func(), error) {
	slots := c.channel(project, max(1, limit))
	release := func() { <-slots }
	select {
	case slots <- struct{}{}:
		return release, nil
	default:
	}
	if err := queued(); err != nil {
		return nil, err
	}
	select {
	case slots <- struct{}{}:
		return release, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}
