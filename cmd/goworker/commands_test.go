package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/agents"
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
			path := writeDoctorManifest(t, root, agents.Codex, tc.binding)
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
	path := writeDoctorManifest(t, root, agents.Fake, nil)
	if err := run(context.Background(), []string{"--state-dir", root, "doctor", path}); err != nil {
		t.Fatal(err)
	}
}

func writeDoctorManifest(t *testing.T, root, adapter string, binding map[string]string) string {
	t.Helper()
	executables := ""
	if binding != nil {
		data, err := json.Marshal(binding)
		if err != nil {
			t.Fatal(err)
		}
		executables = fmt.Sprintf(`"executables":%s,`, data)
	}
	data := fmt.Appendf(nil, `{
		"apiVersion":"goworker/v1",
		%s
		"projects":{"repo":{"root":%q}},
		"profiles":{"agent":{"adapter":%q}},
		"workflows":{"demo":{"projects":["repo"],"steps":[{"id":"agent","type":"agent","profile":"agent"}]}}
	}`, executables, root, adapter)
	path := filepath.Join(root, "config.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
