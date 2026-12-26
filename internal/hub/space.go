package hub

import (
	"context"
	"fmt"
	"log"
	"time"
)

// The free space of the disk of the state directory that the hub wants. They
// are the same on a small board and on a computer, because what a task needs
// does not depend on the machine: below minFreeSpace the copy of a project and
// what it compiles may not fit, and lowFreeSpace leaves room for the builds of a
// few more tasks, so a person has time to act.
const (
	minFreeSpace = 2 << 30
	lowFreeSpace = 5 << 30
)

// cleanEvery is the time between two cleanings for a disk that stays full.
const cleanEvery = time.Minute

// DiskWarning says that the disk of the state directory is running out of room.
type DiskWarning struct {
	FreeBytes, MinimumBytes uint64
	// Blocked is true while no new task starts.
	Blocked bool
	// Message tells a person how much room there is and what to do.
	Message string
}

// DiskWarning returns nil while there is room enough, and when the free space
// cannot be read.
func (h *Hub) DiskWarning() *DiskWarning {
	free, ok := h.free()
	if !ok || free >= lowFreeSpace {
		return nil
	}
	w := &DiskWarning{FreeBytes: free, MinimumBytes: minFreeSpace, Blocked: free < minFreeSpace}
	const gib = 1 << 30
	if w.Blocked {
		w.Message = fmt.Sprintf("The disk is almost full: %.1f GiB free, and starting work needs %d GiB. No new task starts; running ones finish. "+
			"Free some space on the disk of the state directory and work goes on by itself.", float64(free)/gib, minFreeSpace/gib)
	} else {
		w.Message = fmt.Sprintf("The disk is getting full: %.1f GiB free. Below %d GiB no new task starts. "+
			"Free some space on the disk of the state directory.", float64(free)/gib, minFreeSpace/gib)
	}
	return w
}

func (h *Hub) free() (uint64, bool) {
	if h.freeSpace == nil || h.files.Root == "" {
		return 0, false
	}
	free, err := h.freeSpace(h.files.Root)
	return free, err == nil
}

// hasRoom reports whether a new task may start. On a full disk it first empties
// the build caches that no agent uses. Only the dispatcher calls it.
func (h *Hub) hasRoom(ctx context.Context) bool {
	free, ok := h.free()
	if ok && free < minFreeSpace && h.now().Sub(h.cleanedForSpace) >= cleanEvery {
		h.cleanedForSpace = h.now()
		h.caches.Empty(ctx)
		free, ok = h.free()
	}
	lacks := ok && free < minFreeSpace
	if lacks != h.lacksSpace {
		h.lacksSpace = lacks
		if lacks {
			log.Printf("no new task starts: %d bytes free on the disk of the state directory", free)
		} else {
			log.Print("there is room on the disk again: tasks start")
		}
	}
	return !lacks
}
