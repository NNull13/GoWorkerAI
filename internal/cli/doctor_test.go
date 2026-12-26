package cli

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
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

// The disk warning of the daemon shows in doctor, status and the inbox.
func TestDiskWarningIsShown(t *testing.T) {
	onTerminal(t)
	t.Chdir(t.TempDir())
	if err := os.WriteFile(DefaultManifestName, []byte(doctorManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	const message = "The disk is almost full: 1.0 GiB free, and starting work needs 2 GiB. No new task starts."
	c, _ := startRecordingDaemon(t, map[string]canned{
		"GET /config": errorAnswer(http.StatusNotFound, codeNotFound, "not found"),
		"GET /hub":    {body: `{"disk":{"blocked":true,"message":"` + message + `"}}`},
		"GET /inbox":  {body: `{"items":[{"kind":"disk","reason":"` + message + `"}]}`},
	})
	version := func(context.Context, string) (string, error) { return "1.0", nil }
	deps := Deps{
		Adapters: manifest.Adapters{{Name: "ready"}, {Name: "missing"}},
		Registry: agents.NewRegistry(
			agents.Entry{Spec: agents.Spec{Name: "ready"}, Version: version},
			agents.Entry{Spec: agents.Spec{Name: "missing"}, Version: version},
		),
	}
	for _, command := range []string{"doctor", "status", "inbox"} {
		var err error
		got := captureStdout(t, func() { err = Run(t.Context(), deps, c, []string{command}, "") })
		if err != nil || !strings.Contains(got, message) {
			t.Errorf("%s = %v\n%s\nwant the disk warning", command, err, got)
		}
	}
}

// The same, where no socket is needed: each view writes the whole message.
func TestDiskWarningViews(t *testing.T) {
	const message = "The disk is almost full: 1.0 GiB free, and starting work needs 2 GiB. No new task starts; running ones finish."
	var status, inbox strings.Builder
	output{}.viewHub(&status, client.HubStatus{Disk: &client.DiskWarning{Message: message}})
	printInboxItem(&inbox, client.InboxItem{Kind: client.InboxDisk, Reason: message}, "")
	var err error
	doctor := captureStdout(t, func() { err = doctorTable(t.Context(), Deps{}, workflows.Catalog{}, nil, message) })
	if err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string]string{"status": status.String(), "inbox": inbox.String(), "doctor": doctor} {
		if !strings.Contains(got, message) {
			t.Errorf("%s = %q, want the whole disk warning", name, got)
		}
	}
}
