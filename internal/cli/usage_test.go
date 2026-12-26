package cli

import (
	"strings"
	"testing"
)

func TestLimitsCommand(t *testing.T) {
	t.Parallel()
	c, requests := startRecordingDaemon(t, map[string]canned{"GET /limits": {
		body: `{"providers":[{"id":"codex","state":"ok","plan":"plus","windows":[{"group":"","minutes":300,"used_percent":23.1,"resets_at":"2026-12-27T00:00:00Z"}]},{"id":"claude","state":"signed_out","windows":[]}]}`,
	}})
	var out strings.Builder
	if err := limitsReport(t.Context(), c, []string{"--refresh"}, &out); err != nil {
		t.Fatal(err)
	}
	if got := requests(); len(got) != 1 || got[0].URI != "/limits?refresh=1" {
		t.Fatalf("requests = %+v", got)
	}
	for _, want := range []string{"PROVIDER", "plus", "300", "23.1%", "2026-12-27T00:00:00Z", "signed_out"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in %s", want, out.String())
		}
	}
	out.Reset()
	if err := limitsReport(t.Context(), c, []string{"--json"}, &out); err != nil || !strings.Contains(out.String(), `"used_percent":23.1`) {
		t.Fatalf("JSON report = %q, %v", out.String(), err)
	}
	if err := limitsReport(t.Context(), c, []string{"unexpected"}, &out); err == nil || len(requests()) != 2 {
		t.Fatalf("invalid arguments reached daemon: %v", err)
	}
}
