package app

import (
	"context"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

const feedWait = 25 * time.Second
const feedPageSize = 1000 // the most that the daemon gives

type liveFeed struct {
	api                     *client.Client
	mu                      sync.Mutex
	changed                 chan struct{}
	events                  []client.Event
	after, discardedThrough int64
	more                    bool // the daemon has later events than the last page read
	err                     error
	// observe sees every page the loop reads, before the next read. Set it before run.
	observe func(context.Context, []client.Event)
	// retry is the wait after a failed read. It stays short, because a try on a
	// local socket costs nothing and the window shows the daemon as gone until
	// one works. Set it before run.
	retry time.Duration
}

func newLiveFeed(api *client.Client) *liveFeed {
	return &liveFeed{api: api, changed: make(chan struct{}), retry: time.Second}
}

func (f *liveFeed) run(ctx context.Context) {
	var lastSeq int64
	for ctx.Err() == nil {
		page, err := f.api.Events(ctx, lastSeq, client.EventsOptions{Wait: feedWait, Limit: feedPageSize})
		if ctx.Err() != nil {
			return
		}
		lastSeq = f.publish(page, err)
		if err == nil {
			if f.observe != nil {
				f.observe(ctx, page.Events)
			}
			continue
		}
		timer := time.NewTimer(f.retry)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (f *liveFeed) publish(page client.EventsPage, err error) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	wasOffline := f.err != nil
	f.err, f.more = err, page.More
	for _, event := range page.Events {
		if event.Seq > f.after {
			f.events = append(f.events, event)
			f.after = event.Seq
		}
	}
	if n := len(f.events) - 2*feedPageSize; n > 0 {
		f.discardedThrough = f.events[n-1].Seq
		f.events = slices.Clone(f.events[n:])
	}
	if len(page.Events) > 0 || err != nil || wasOffline {
		close(f.changed)
		f.changed = make(chan struct{})
	}
	return f.after
}

func (f *liveFeed) read(parent context.Context, after int64) (client.EventsPage, error) {
	ctx, cancel := context.WithTimeout(parent, feedWait)
	defer cancel()
	for waited := false; ; waited = true {
		f.mu.Lock()
		if after < f.discardedThrough {
			// A slow or newly opened view can replay history from the durable feed.
			f.mu.Unlock()
			return f.api.Events(ctx, after, client.EventsOptions{Limit: feedPageSize})
		}
		i := sort.Search(len(f.events), func(i int) bool { return f.events[i].Seq > after })
		end := min(i+feedPageSize, len(f.events))
		events, more := slices.Clone(f.events[i:end]), f.more || end < len(f.events)
		changed, err := f.changed, f.err
		f.mu.Unlock()
		if len(events) > 0 {
			return client.EventsPage{Events: events, Next: events[len(events)-1].Seq, More: more}, nil
		}
		// The stored error may be old: report it only if the next try fails too.
		if err != nil && waited {
			return client.EventsPage{}, err
		}
		select {
		case <-ctx.Done():
			if err := parent.Err(); err != nil {
				return client.EventsPage{}, err
			}
			return client.EventsPage{Events: []client.Event{}, Next: after}, nil
		case <-changed:
		}
	}
}
