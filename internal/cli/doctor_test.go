package cli

import (
	"context"
	"encoding/json"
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

func TestDoctorProjectOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(doctorManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	deps := Deps{Adapters: manifest.Adapters{{Name: "ready"}, {Name: "missing"}}, Registry: agents.NewRegistry()}
	var runErr error
	jsonOutput := captureStdout(t, func() { runErr = Run(t.Context(), deps, nil, []string{"doctor", path, "--json"}, "") })
	if runErr != nil || !strings.Contains(jsonOutput, `"project":"repo"`) || !strings.Contains(jsonOutput, `"folder":"/work/repo"`) || !strings.Contains(jsonOutput, `"ok":false`) {
		t.Fatalf("JSON output = %q, %v", jsonOutput, runErr)
	}
	onTerminal(t)
	textOutput := captureStdout(t, func() { runErr = Run(t.Context(), deps, nil, []string{"doctor", path}, "") })
	if runErr != nil || !strings.Contains(textOutput, "PROJECT") || !strings.Contains(textOutput, "/work/repo") || !strings.Contains(textOutput, "folder does not exist") {
		t.Fatalf("terminal output = %q, %v", textOutput, runErr)
	}
}

const doctorManifest = `apiVersion: goworker/v1
projects:
  repo: {root: /work/repo}
profiles:
  dev: {adapter: ready}
  other: {adapter: missing, effort: high}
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
	unpublished, _ := startRecordingDaemon(t, map[string]canned{"GET /config/doctor": errorAnswer(http.StatusNotFound, codeNotFound, "not found")})
	olderUnpublished, _ := startRecordingDaemon(t, map[string]canned{
		"GET /config/doctor": {status: http.StatusNotFound, body: "404 page not found\n"},
		"GET /config":        errorAnswer(http.StatusNotFound, codeNotFound, "not found"),
	})
	down := client.New(filepath.Join(t.TempDir(), "none"))
	for _, tt := range []struct {
		c    *client.Client
		code int
		want string
	}{
		{unpublished, 3, "no configuration is published yet; write a configuration with goworker init, or name one: goworker doctor FILE"},
		{olderUnpublished, 3, "no configuration is published yet; write a configuration with goworker init, or name one: goworker doctor FILE"},
		{down, 5, "the daemon is not running; write a configuration with goworker init, or name one: goworker doctor FILE"},
	} {
		if err := Run(t.Context(), deps, tt.c, []string{"doctor"}, ""); ExitStatus(err) != tt.code || err.Error() != tt.want {
			t.Errorf("doctor without a file = %d %v, want %d %s", ExitStatus(err), err, tt.code, tt.want)
		}
	}
	if err := os.WriteFile(DefaultManifestName, []byte(doctorManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []*client.Client{unpublished, olderUnpublished, down} {
		var err error
		got := captureStdout(t, func() { err = Run(t.Context(), deps, c, []string{"doctor"}, "") })
		const want = `PROFILE  TOOL     VERSION                              SIGN-IN    EFFORT         FILES      NETWORK
dev      ready    1.0                                  logged in  agent default  read only  no
other    missing  not ready: missing is not installed             high                      
third    ready    1.0                                  logged in  agent default  read only  no

PROJECT  FOLDER      STATUS
repo     /work/repo  folder does not exist; restore it or update the project folder in the configuration; checked as the doctor user; daemon access may differ
warning: ready: reads the keychain
`
		if got != want || err == nil || err.Error() != "profile other: missing is not installed" {
			t.Errorf("doctor = %v\n%s\nwant\n%s", err, got, want)
		}
	}
}

// A tool that does not answer still shows the effort that its profile asks for.
func TestDoctorEffortOfAToolThatIsNotReady(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(doctorManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	version := func(context.Context, string) (string, error) { return "", errors.New("not installed") }
	deps := Deps{
		Adapters: manifest.Adapters{{Name: "ready"}, {Name: "missing"}},
		Registry: agents.NewRegistry(
			agents.Entry{Spec: agents.Spec{Name: "ready"}, Version: version},
			agents.Entry{Spec: agents.Spec{Name: "missing"}, Version: version},
		),
	}
	var runErr error
	got := captureStdout(t, func() { runErr = Run(t.Context(), deps, nil, []string{"doctor", path, "--json"}, "") })
	if runErr == nil || runErr.Error() != "profile dev: not installed" {
		t.Errorf("doctor error = %v", runErr)
	}
	for _, want := range []string{
		`{"access":"read_only","adapter":"ready","effort":"agent default","error":"not installed","network":"false","profile":"dev"}`,
		`{"access":"read_only","adapter":"missing","effort":"high","error":"not installed","network":"false","profile":"other"}`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("doctor = %s\nwant the row %s", got, want)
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
		"GET /config/doctor": errorAnswer(http.StatusNotFound, codeNotFound, "not found"),
		"GET /hub":           {body: `{"disk":{"blocked":true,"message":"` + message + `"}}`},
		"GET /inbox":         {body: `{"items":[{"kind":"disk","reason":"` + message + `"}]}`},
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
	doctor := captureStdout(t, func() { err = doctorTable(t.Context(), Deps{}, workflows.Catalog{}, nil, message, nil) })
	if err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string]string{"status": status.String(), "inbox": inbox.String(), "doctor": doctor} {
		if !strings.Contains(got, message) {
			t.Errorf("%s = %q, want the whole disk warning", name, got)
		}
	}
}

func TestDoctorUsesDaemonProjectResults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(doctorManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	adapters := manifest.Adapters{{Name: "ready"}, {Name: "missing"}}
	data, err := manifest.LoadSnapshot(path, adapters)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(client.ConfigDoctor{Revision: client.Revision{Data: data}, Projects: []client.ProjectDoctor{{Project: "repo", Folder: "/work/repo", Status: "daemon cannot write"}}})
	if err != nil {
		t.Fatal(err)
	}
	c, _ := startRecordingDaemon(t, map[string]canned{"GET /config/doctor": {body: string(body)}})
	deps := Deps{Adapters: adapters, Registry: agents.NewRegistry()}
	var runErr error
	output := captureStdout(t, func() { runErr = Run(t.Context(), deps, c, []string{"doctor", "--json"}, "") })
	if runErr != nil || !strings.Contains(output, "daemon cannot write") || strings.Contains(output, "folder does not exist") {
		t.Fatalf("doctor = %q, %v", output, runErr)
	}
}

func TestDoctorChecksPublishedProjectsLocallyOnOlderDaemon(t *testing.T) {
	t.Chdir(t.TempDir())
	adapters := manifest.Adapters{{Name: "ready"}, {Name: "missing"}}
	root := filepath.Join(t.TempDir(), "missing")
	path := filepath.Join(t.TempDir(), "goworker.yaml")
	if err := os.WriteFile(path, []byte(strings.Replace(doctorManifest, "/work/repo", root, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := manifest.LoadSnapshot(path, adapters)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(client.Revision{ID: "published", Data: data})
	if err != nil {
		t.Fatal(err)
	}
	c, requests := startRecordingDaemon(t, map[string]canned{
		"GET /config/doctor": {status: http.StatusNotFound, body: "404 page not found\n"},
		"GET /config":        {body: string(body)},
	})
	deps := Deps{Adapters: adapters, Registry: agents.NewRegistry()}
	var runErr error
	output := captureStdout(t, func() { runErr = Run(t.Context(), deps, c, []string{"doctor", "--json"}, "") })
	if runErr != nil {
		t.Fatal(runErr)
	}
	if seen := requests(); len(seen) < 2 || seen[0].URI != "/config/doctor" || seen[1].URI != "/config" {
		t.Fatalf("requests = %+v", seen)
	}
	rows := strings.Split(strings.TrimSpace(output), "\n")
	var project client.ProjectDoctor
	if err := json.Unmarshal([]byte(rows[len(rows)-1]), &project); err != nil {
		t.Fatal(err)
	}
	if project.Project != "repo" || project.Folder != root || project.OK ||
		!strings.Contains(project.Status, "folder does not exist") || !strings.Contains(project.Status, "checked as the doctor user") {
		t.Fatalf("project diagnostic = %+v", project)
	}
}
