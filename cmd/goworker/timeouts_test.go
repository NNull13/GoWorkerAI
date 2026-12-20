package main

import (
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/manifest"
)

// The daemon trusts manifest.Parse for every timeout and keeps no defaults of
// its own: a manifest that omits them must come back with the config defaults.
func TestParsedManifestCarriesConfigDefaultTimeouts(t *testing.T) {
	cfg, err := manifest.Parse([]byte(`{
  "apiVersion": "goworker/v1",
  "projects": {"p": {"root": "/srv/p", "check": {"argv": ["/usr/bin/true"]}}},
  "profiles": {"a": {"adapter": "fake", "instructions": "x"}},
  "workflows": {"w": {"projects": ["p"], "steps": [{"id": "s", "type": "agent", "profile": "a"}]}}
}`), manifestAdapters())
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ got, want time.Duration }{
		"profile":  {cfg.Profiles["a"].Timeout, manifest.DefaultProfileTimeout},
		"check":    {cfg.Projects["p"].Check.Timeout, manifest.DefaultCheckTimeout},
		"approval": {cfg.ApprovalTimeout, manifest.DefaultApprovalTimeout},
	} {
		if tc.got != tc.want {
			t.Errorf("%s timeout = %s, want %s", name, tc.got, tc.want)
		}
	}
}
