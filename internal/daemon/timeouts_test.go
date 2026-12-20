package daemon

import (
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/adapters/agents"
	"github.com/NNull13/GoWorkerAI/internal/config"
)

// The daemon trusts config.Parse for every timeout and keeps no defaults of
// its own: a manifest that omits them must come back with the config defaults.
func TestParsedManifestCarriesConfigDefaultTimeouts(t *testing.T) {
	cfg, err := config.Parse([]byte(`{
  "apiVersion": "goworker/v1",
  "projects": {"p": {"root": "/srv/p", "check": {"argv": ["/usr/bin/true"]}}},
  "profiles": {"a": {"adapter": "fake", "instructions": "x"}},
  "workflows": {"w": {"projects": ["p"], "steps": [{"id": "s", "type": "agent", "profile": "a"}]}}
}`), agents.Specs())
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		spec string
		want string
	}{
		"profile":  {cfg.Profiles["a"].Timeout, config.DefaultProfileTimeout.String()},
		"check":    {cfg.Projects["p"].Check.Timeout, config.DefaultCheckTimeout.String()},
		"approval": {cfg.Approvals.Timeout, config.DefaultApprovalTimeout.String()},
	} {
		d, err := parseTimeout(tc.spec)
		if err != nil || d.String() != tc.want {
			t.Errorf("%s timeout = %v, %v; want %s", name, d, err, tc.want)
		}
	}
	for _, bad := range []string{"", "soon", "-1s", "0s"} {
		if _, err := parseTimeout(bad); err == nil {
			t.Errorf("parseTimeout(%q) accepted", bad)
		}
	}
}
