//go:build unix

package codex

import (
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/platform/process"
)

func TestRawMessagesAreBounded(t *testing.T) {
	big := strings.Repeat("x", 200<<10)
	lines := []string{
		`{"type":"item.started","pad":"` + big + `"}`,
		`{"type":"item.completed","item":{"type":"command_execution","pad":"` + big + `"}}`,
		big,
	}
	var evs []agents.Event
	p := newParser(func(e agents.Event) { evs = append(evs, e) })
	for _, l := range lines {
		p.lines.Write([]byte(l + "\n"))
	}
	p.lines.Flush()
	if len(evs) != len(lines) {
		t.Fatalf("got %d events, want %d", len(evs), len(lines))
	}
	for i, e := range evs {
		if e.Kind != agents.EventMessage || len(e.Text) > process.TailLimit {
			t.Errorf("event %d: kind %s, %d bytes", i, e.Kind, len(e.Text))
		}
	}
}
