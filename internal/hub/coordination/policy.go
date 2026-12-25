package coordination

import (
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// wakeAction is what the wake policy does with a waiting coordinator.
type wakeAction int

const (
	wakeNone wakeAction = iota
	wakeNow
	// wakeIdleDone ends a coordinator with no open children and no news.
	wakeIdleDone
)

// decideWake applies a wake step's policy to a waiting coordinator. A child
// failure wakes at once; other waking kinds wait for the batch window unless
// no child is still open. Kinds outside wake.on never wake alone while
// children are open, but they are delivered with the next wake. Open
// children keep the coordinator waiting however long they take, for example
// during a long human approval; each child is bounded by its own limits. A
// spent budget waits for a person: it neither wakes, ends, nor times out.
func decideWake(wake workflows.Wake, w storage.WaitingTask, now time.Time) wakeAction {
	if w.Reason == storage.WakeBudgetSpent {
		return wakeNone
	}
	var oldest time.Time
	for _, event := range w.Mailbox {
		if !wake.Wakes(event.Kind) {
			continue
		}
		if event.Kind == workflows.MailboxChildFailed {
			return wakeNow
		}
		if oldest.IsZero() {
			oldest = event.At
		}
	}
	switch {
	case !oldest.IsZero() && !now.Before(oldest.Add(wake.Batch)):
		return wakeNow
	case len(w.Mailbox) > 0 && w.OpenChildren == 0:
		return wakeNow
	case len(w.Mailbox) == 0 && w.OpenChildren == 0:
		return wakeIdleDone
	default:
		return wakeNone
	}
}
