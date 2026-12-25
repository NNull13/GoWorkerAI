package coordination

import (
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestDecideWake(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	wake := workflows.Wake{On: workflows.DefaultWakeOn, Batch: 2 * time.Minute, MaxWakes: 3}
	event := func(kind string, age time.Duration) storage.MailboxEvent {
		return storage.MailboxEvent{Seq: 1, Kind: kind, At: now.Add(-age)}
	}
	for _, tt := range []struct {
		name    string
		waiting storage.WaitingTask
		want    wakeAction
	}{
		{"fresh result waits for the batch", storage.WaitingTask{OpenChildren: 1,
			Mailbox: []storage.MailboxEvent{event(workflows.MailboxChildFinished, time.Minute)}}, wakeNone},
		{"batch elapsed", storage.WaitingTask{OpenChildren: 1,
			Mailbox: []storage.MailboxEvent{event(workflows.MailboxChildFinished, 2*time.Minute)}}, wakeNow},
		{"failure is urgent", storage.WaitingTask{OpenChildren: 1,
			Mailbox: []storage.MailboxEvent{event(workflows.MailboxApprovalRequested, 0), event(workflows.MailboxChildFailed, 0)}}, wakeNow},
		{"no open child skips the batch", storage.WaitingTask{
			Mailbox: []storage.MailboxEvent{event(workflows.MailboxChildFinished, 0)}}, wakeNow},
		{"non-waking kind waits while children run", storage.WaitingTask{OpenChildren: 1,
			Mailbox: []storage.MailboxEvent{event(workflows.MailboxApprovalRequested, 3*time.Minute)}}, wakeNone},
		{"idle without children succeeds", storage.WaitingTask{}, wakeIdleDone},
		{"open child in a long approval never times out", storage.WaitingTask{OpenChildren: 1,
			Mailbox: []storage.MailboxEvent{event(workflows.MailboxApprovalRequested, 999*time.Hour)}}, wakeNone},
		{"spent budget waits for a human", storage.WaitingTask{Task: tasks.Task{Reason: storage.WakeBudgetSpent},
			OpenChildren: 1, Mailbox: []storage.MailboxEvent{event(workflows.MailboxChildFailed, 0)}}, wakeNone},
		{"spent budget never times out", storage.WaitingTask{Task: tasks.Task{Reason: storage.WakeBudgetSpent},
			OpenChildren: 1}, wakeNone},
		{"spent budget never ends on its own", storage.WaitingTask{Task: tasks.Task{Reason: storage.WakeBudgetSpent},
			Mailbox: []storage.MailboxEvent{event(workflows.MailboxChildFinished, 100*time.Hour)}}, wakeNone},
		{"due wake keeps its policy", storage.WaitingTask{Task: tasks.Task{Reason: storage.WakeDue}, OpenChildren: 1,
			Mailbox: []storage.MailboxEvent{event(workflows.MailboxChildFinished, 2*time.Minute)}}, wakeNow},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := decideWake(wake, tt.waiting, now); got != tt.want {
				t.Fatalf("decideWake = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestDecideWakeHonorsWakeOn(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	event := func(kind string, age time.Duration) storage.MailboxEvent {
		return storage.MailboxEvent{Seq: 1, Kind: kind, At: now.Add(-age)}
	}
	for _, tt := range []struct {
		name    string
		on      []string
		waiting storage.WaitingTask
		want    wakeAction
	}{
		{"a failure outside wake.on is not urgent", []string{workflows.MailboxChildFinished}, storage.WaitingTask{OpenChildren: 1,
			Mailbox: []storage.MailboxEvent{event(workflows.MailboxChildFailed, time.Hour)}}, wakeNone},
		{"a failure outside wake.on comes with the last child", []string{workflows.MailboxChildFinished}, storage.WaitingTask{
			Mailbox: []storage.MailboxEvent{event(workflows.MailboxChildFailed, 0)}}, wakeNow},
		{"a listed kind wakes after the batch", []string{workflows.MailboxApprovalRequested}, storage.WaitingTask{OpenChildren: 1,
			Mailbox: []storage.MailboxEvent{event(workflows.MailboxApprovalRequested, 2*time.Minute)}}, wakeNow},
		{"the batch counts from the oldest waking event", workflows.DefaultWakeOn, storage.WaitingTask{OpenChildren: 2,
			Mailbox: []storage.MailboxEvent{event(workflows.MailboxApprovalRequested, time.Hour), event(workflows.MailboxChildFinished, time.Minute)}}, wakeNone},
	} {
		t.Run(tt.name, func(t *testing.T) {
			wake := workflows.Wake{On: tt.on, Batch: 2 * time.Minute, MaxWakes: 3}
			if got := decideWake(wake, tt.waiting, now); got != tt.want {
				t.Fatalf("decideWake = %d, want %d", got, tt.want)
			}
		})
	}
}
