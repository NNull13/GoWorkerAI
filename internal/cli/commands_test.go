package cli

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
)

const railsManifest = `apiVersion: goworker/v1
projects:
  repo: {root: /work/repo}
profiles:
  dev: {adapter: fake}
workflows:
  plain:
    projects: [repo]
    steps: [{id: a, type: agent, profile: dev}]
  strict:
    projects: [repo]
    rails: {approval: {policy: always}, paths: {deny: [go.mod]}}
    steps: [{id: a, type: agent, profile: dev}]
approvals: {timeout: 2h}
`

func TestConfigValidateJSONShowsEffectiveRails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "goworker.yaml")
	if err := os.WriteFile(path, []byte(railsManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	adapters := manifest.Adapters{{Name: "fake"}}

	plain := captureRunStdout(t, func() error { return ConfigCommand(t.Context(), adapters, nil, []string{"validate", path}) })
	var basic map[string]any
	if err := json.Unmarshal(plain, &basic); err != nil || basic["valid"] != true || basic["rails"] != nil {
		t.Fatalf("validate output = %s, %v", plain, err)
	}

	out := captureRunStdout(t, func() error {
		return ConfigCommand(t.Context(), adapters, nil, []string{"validate", path, "--json"})
	})
	var result struct {
		Valid bool `json:"valid"`
		Rails map[string]map[string]struct {
			Approval struct{ Policy, Timeout string } `json:"approval"`
			Git      struct {
				ProtectedBranches []string `json:"protected_branches"`
				Push              string   `json:"push"`
			} `json:"git"`
			Paths struct{ Deny []string } `json:"paths"`
		} `json:"rails"`
	}
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatalf("decode %s: %v", out, err)
	}
	plainRails, strict := result.Rails["plain"]["repo"], result.Rails["strict"]["repo"]
	if !result.Valid || plainRails.Approval.Policy != "by_risk" || plainRails.Approval.Timeout != "2h0m0s" ||
		len(plainRails.Paths.Deny) != 3 || plainRails.Git.Push != "deny" || len(plainRails.Git.ProtectedBranches) != 2 {
		t.Fatalf("plain rails = %+v in %s", plainRails, out)
	}
	if strict.Approval.Policy != "always" || len(strict.Paths.Deny) != 4 || strict.Paths.Deny[3] != "go.mod" {
		t.Fatalf("strict rails = %+v in %s", strict, out)
	}

	if err := ConfigCommand(t.Context(), adapters, nil, []string{"validate", path, "--yaml"}); err == nil {
		t.Fatal("unknown flag accepted")
	}
}

func captureRunStdout(t *testing.T, run func() error) []byte {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = w
	runErr := run()
	os.Stdout = saved
	w.Close()
	data, err := io.ReadAll(r)
	if err != nil || runErr != nil {
		t.Fatalf("output %s, read %v, run %v", data, err, runErr)
	}
	return data
}
