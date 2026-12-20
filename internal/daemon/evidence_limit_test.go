package daemon

import (
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

// A step whose workspace diff exceeds the evidence capture limit must fail the
// task instead of storing or approving truncated evidence.
func TestDaemonFailsTaskWhenEvidenceExceedsCaptureLimit(t *testing.T) {
	d := startDaemonTest(t)
	// The check writes a 5 MB file, larger than the 4 MiB capture limit once diffed.
	d.check = []string{"/bin/sh", "-c", "head -c 5000000 /dev/zero | tr '\\0' 'x' > big.txt"}
	d.publish(t, "none", "demo", "Implement the request.")
	task := d.submit(t, "oversize", "produces oversized evidence")

	failed := d.awaitTask(t, task.ID, tasks.Failed)
	for _, want := range []string{"capture workspace", "capture limit"} {
		if !strings.Contains(failed.Reason, want) {
			t.Errorf("failure reason %q lacks %q", failed.Reason, want)
		}
	}
	for _, ev := range d.events(t, task.ID) {
		if strings.Contains(string(ev.Kind), "complete") && ev.Step > 0 {
			t.Errorf("oversized step recorded as completed: %+v", ev)
		}
	}
}
