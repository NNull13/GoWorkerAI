package sqlite

import (
	"path/filepath"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestStartApprovalSwitchRecordsOnlyChanges(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "state.sqlite"))
	for _, on := range []bool{true, true, false, false} {
		if err := s.SetStartApproval(t.Context(), on); err != nil {
			t.Fatal(err)
		}
		if status, err := s.HubStatus(t.Context()); err != nil || status.StartApproval != on {
			t.Fatalf("start approval = %v, %v; want %v", status.StartApproval, err, on)
		}
	}
	for _, kind := range []tasks.EventKind{tasks.StartApprovalOn, tasks.StartApprovalOff} {
		var count int
		if err := s.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM events WHERE kind = ?", kind).Scan(&count); err != nil || count != 1 {
			t.Fatalf("%s events = %d, %v; want 1", kind, count, err)
		}
	}
}
