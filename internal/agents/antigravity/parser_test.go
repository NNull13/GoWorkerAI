package antigravity

import (
	"github.com/NNull13/GoWorkerAI/internal/agents"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSyntheticReplay(t *testing.T) {
	for _, name := range []string{"success", "edit", "denied", "error"} {
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", "synthetic-"+name+".jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			var events []agents.Event
			p := newParser("/workspace", func(e agents.Event) { events = append(events, e) })
			p.lines.Write(data)
			p.lines.Flush()
			if !p.result || p.session != "session-1" {
				t.Fatal(p)
			}
			if (name == "denied" || name == "error") != (p.failure != "") {
				t.Fatalf("failure %q", p.failure)
			}
			if len(events) < 2 {
				t.Fatal(events)
			}
			if name == "edit" {
				found := false
				for _, e := range events {
					if e.Kind == agents.EventFileChange && e.Path == "hello.txt" {
						found = true
					}
				}
				if !found {
					t.Fatal(events)
				}
			}
		})
	}
}
func TestQuota(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	q := quota("RESOURCE_EXHAUSTED Resets in 2h 42m", now)
	if q == nil || !q.ResumeAt.Equal(now.Add(2*time.Hour+42*time.Minute)) {
		t.Fatal(q)
	}
	if quota("ordinary error", now) != nil {
		t.Fatal("false quota")
	}
	if q = quota("Individual quota reached", now); q == nil || !q.ResumeAt.IsZero() {
		t.Fatal(q)
	}
}
func TestUnknown(t *testing.T) {
	var got string
	p := newParser("/workspace", func(e agents.Event) { got = e.Text })
	p.lines.Write([]byte("not json\n"))
	if !strings.Contains(got, "not json") {
		t.Fatal(got)
	}
}
