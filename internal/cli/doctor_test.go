package cli

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
)

const doctorManifest = `apiVersion: goworker/v1
projects:
  repo: {root: /work/repo}
profiles:
  dev: {adapter: ready}
  other: {adapter: missing}
  third: {adapter: ready}
workflows:
  plain:
    projects: [repo]
    steps: [{id: a, type: agent, profile: dev}]
`

// Before the first publication, doctor looks at the file of the folder and says
// everything that is not ready in one run.
func TestDoctorBeforeAnythingIsPublished(t *testing.T) {
	onTerminal(t)
	t.Chdir(t.TempDir())
	version := func(text string, err error) func(context.Context, string) (string, error) {
		return func(context.Context, string) (string, error) { return text, err }
	}
	deps := Deps{
		Adapters: manifest.Adapters{{Name: "ready"}, {Name: "missing"}},
		Registry: agents.NewRegistry(
			agents.Entry{Spec: agents.Spec{Name: "ready"}, Version: version("1.0", nil)},
			agents.Entry{Spec: agents.Spec{Name: "missing"}, Version: version("", errors.New("missing is not installed"))},
		),
		Auth:     map[string]func(context.Context, string) string{"ready": func(context.Context, string) string { return "logged in" }},
		Warnings: map[string]string{"ready": "reads the keychain"},
	}
	unpublished, _ := startRecordingDaemon(t, map[string]canned{"GET /config": errorAnswer(http.StatusNotFound, codeNotFound, "not found")})
	down := client.New(filepath.Join(t.TempDir(), "none"))
	for _, tt := range []struct {
		c    *client.Client
		code int
		want string
	}{
		{unpublished, 3, "no configuration is published yet; write a configuration with goworker init, or name one: goworker doctor FILE"},
		{down, 5, "the daemon is not running; write a configuration with goworker init, or name one: goworker doctor FILE"},
	} {
		if err := Run(t.Context(), deps, tt.c, []string{"doctor"}, ""); ExitStatus(err) != tt.code || err.Error() != tt.want {
			t.Errorf("doctor without a file = %d %v, want %d %s", ExitStatus(err), err, tt.code, tt.want)
		}
	}
	if err := os.WriteFile(DefaultManifestName, []byte(doctorManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []*client.Client{unpublished, down} {
		var err error
		got := captureStdout(t, func() { err = Run(t.Context(), deps, c, []string{"doctor"}, "") })
		const want = `PROFILE  TOOL     VERSION                              SIGN-IN    FILES      NETWORK
dev      ready    1.0                                  logged in  read only  no
other    missing  not ready: missing is not installed                        
third    ready    1.0                                  logged in  read only  no
warning: ready: reads the keychain
`
		if got != want || err == nil || err.Error() != "profile other: missing is not installed" {
			t.Errorf("doctor = %v\n%s\nwant\n%s", err, got, want)
		}
	}
}
