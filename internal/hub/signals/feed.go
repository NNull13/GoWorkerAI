package signals

import (
	"sync"
)

// Feed broadcasts committed writes to all readers waiting for the next audit event.
// Its zero value is ready to use.
type Feed struct {
	mu      sync.Mutex
	changed chan struct{}
	tasks   map[string]chan struct{}
}

// Watch returns a channel that closes when something of the task is stored, or of any
// task when taskID is empty.
func (f *Feed) Watch(taskID string) <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	if taskID != "" {
		if f.tasks == nil {
			f.tasks = make(map[string]chan struct{})
		}
		if f.tasks[taskID] == nil {
			f.tasks[taskID] = make(chan struct{})
		}
		return f.tasks[taskID]
	}
	if f.changed == nil {
		f.changed = make(chan struct{})
	}
	return f.changed
}

// SignalTasks wakes who watches those tasks.
func (f *Feed) SignalTasks(ids []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.changed != nil {
		close(f.changed)
		f.changed = nil
	}
	for _, id := range ids {
		if id == "" {
			for task, ch := range f.tasks {
				close(ch)
				delete(f.tasks, task)
			}
			continue
		}
		if f.tasks[id] != nil {
			close(f.tasks[id])
			delete(f.tasks, id)
		}
	}
}

// Signal wakes everybody.
func (f *Feed) Signal() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.changed != nil {
		close(f.changed)
		f.changed = nil
	}
	for id, ch := range f.tasks {
		close(ch)
		delete(f.tasks, id)
	}
}
