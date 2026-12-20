package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/adapters/agents"
	"github.com/NNull13/GoWorkerAI/internal/config"
	"github.com/NNull13/GoWorkerAI/internal/daemon"
)

func TestDoctorResolvesCodexExecutable(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "codex")
	script := "#!/bin/sh\n[ \"$#\" -eq 1 ] && [ \"$1\" = --version ] || exit 1\nprintf '%s\\n' 'codex-cli 9.9.9'\n"
	if err := os.WriteFile(executable, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name    string
		path    string
		binding map[string]string
	}{
		{name: "PATH", path: filepath.Dir(executable)},
		{name: "absolute path", path: t.TempDir(), binding: map[string]string{agents.Codex: executable}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PATH", tc.path)
			root := t.TempDir()
			manifest, err := (config.Config{
				APIVersion:  config.APIVersion,
				Executables: tc.binding,
				Projects:    map[string]config.Project{"repo": {Root: root}},
				Profiles:    map[string]config.Profile{"agent": {Adapter: agents.Codex}},
				Workflows: map[string]config.Workflow{"demo": {
					Projects: []string{"repo"},
					Steps:    []config.Step{{ID: "agent", Type: config.StepAgent, Profile: "agent"}},
				}},
			}).Canonical(daemon.Adapters())
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "config.json")
			if err := os.WriteFile(path, manifest, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := run(context.Background(), []string{"--state-dir", root, "doctor", path}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Doctor asks only the entry that has a Version. A fake profile must pass
// with no codex anywhere on PATH.
func TestDoctorSkipsAdaptersWithoutVersion(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	root := t.TempDir()
	manifest, err := (config.Config{
		APIVersion: config.APIVersion,
		Projects:   map[string]config.Project{"repo": {Root: root}},
		Profiles:   map[string]config.Profile{"agent": {Adapter: agents.Fake}},
		Workflows: map[string]config.Workflow{"demo": {
			Projects: []string{"repo"},
			Steps:    []config.Step{{ID: "agent", Type: config.StepAgent, Profile: "agent"}},
		}},
	}).Canonical(daemon.Adapters())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "config.json")
	if err := os.WriteFile(path, manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), []string{"--state-dir", root, "doctor", path}); err != nil {
		t.Fatal(err)
	}
}
