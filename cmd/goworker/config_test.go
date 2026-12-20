package main

import (
	"context"
	"encoding/json"
	"github.com/NNull13/GoWorkerAI/internal/cli"

	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/client"
)

func TestApplyExpectCurrent(t *testing.T) {
	repo := gitRepo(t, "go.mod")
	if err := cli.InitCommand(context.Background(), []string{"--dir", repo}); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(repo, cli.DefaultManifestName)
	ctx, c := startDaemon(t)

	if id, err := cli.CurrentRevision(ctx, c); err != nil || id != "none" {
		t.Fatalf("currentRevision with no config = %q, %v", id, err)
	}
	if err := cli.ConfigCommand(ctx, manifestAdapters(), c, []string{"apply", manifest, "--expect", "current"}); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	first, err := c.GetConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := cli.CurrentRevision(ctx, c); err != nil || id != first.ID {
		t.Fatalf("currentRevision = %q, %v; want %q", id, err, first.ID)
	}
	// A stale explicit revision still conflicts: compare-and-set is unchanged.
	err = cli.ConfigCommand(ctx, manifestAdapters(), c, []string{"apply", manifest, "--expect", "rev_stale"})
	var api *client.APIError
	if !errors.As(err, &api) || api.Code != "REVISION_CONFLICT" {
		t.Fatalf("stale expect err = %v, want REVISION_CONFLICT", err)
	}
}

func TestCurrentRevisionOnlyTreatsNotFoundAsNone(t *testing.T) {
	ctx, c := startDaemon(t)
	// A transport failure is not "no active revision".
	broken := client.New(filepath.Join(t.TempDir(), "missing.sock"))
	if id, err := cli.CurrentRevision(ctx, broken); err == nil {
		t.Fatalf("currentRevision on a dead socket = %q, nil; want an error", id)
	}
	if id, err := cli.CurrentRevision(ctx, c); err != nil || id != "none" {
		t.Fatalf("currentRevision = %q, %v; want none", id, err)
	}
}

func TestApplyExpectCurrentKeepsCompareAndSet(t *testing.T) {
	repo := gitRepo(t, "go.mod")
	if err := cli.InitCommand(context.Background(), []string{"--dir", repo}); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(repo, cli.DefaultManifestName)
	ctx, c := startDaemon(t)
	if err := cli.ConfigCommand(ctx, manifestAdapters(), c, []string{"apply", manifest, "--expect", "none"}); err != nil {
		t.Fatal(err)
	}

	// Another operator publishes a different revision after the CLI read the
	// current one and before it writes.
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(repo, "other.yaml")
	changed := strings.Replace(string(data), "timeout: 24h", "timeout: 12h", 1)
	if changed == string(data) {
		t.Fatal("test manifest edit did not apply")
	}
	if err := os.WriteFile(other, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cli.AfterCurrentRevision = func() {} })
	cli.AfterCurrentRevision = func() {
		cli.AfterCurrentRevision = func() {}
		if err := cli.ConfigCommand(ctx, manifestAdapters(), c, []string{"apply", other, "--expect", "current", "--yes"}); err != nil {
			t.Errorf("concurrent publish: %v", err)
		}
	}

	err = cli.ConfigCommand(ctx, manifestAdapters(), c, []string{"apply", manifest, "--expect", "current"})
	var api *client.APIError
	if !errors.As(err, &api) || api.Code != "REVISION_CONFLICT" {
		t.Fatalf("err = %v, want REVISION_CONFLICT", err)
	}
	if got := cli.ExitStatus(err); got != 4 {
		t.Fatalf("exit status = %d, want 4", got)
	}
}

func TestConfigDirectMCPWarnings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "manifest.json")
	data := `{"apiVersion":"goworker/v1","projects":{"p":{"root":"/tmp/repo"}},"profiles":{"p":{"adapter":"fake","tools":["server.read"]}},"workflows":{"w":{"projects":["p"],"steps":[{"id":"a","type":"agent","profile":"p"}]}},"tools":[{"name":"server","kind":"mcp","command":"/bin/server","protocol_version":"v1","mode":"direct","expose":["read"],"effect":false}]}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	warning := "direct MCP server server bypasses the broker: calls are not checked or audited by GoWorkerAI"
	ctx, c := startDaemon(t)
	for _, args := range [][]string{{"validate", path}, {"apply", path, "--expect", "none"}} {
		var stdout, stderr string
		stderr = captureCLIStream(t, &os.Stderr, func() {
			stdout = captureStdout(t, func() {
				if err := cli.ConfigCommand(ctx, manifestAdapters(), c, args); err != nil {
					t.Fatal(err)
				}
			})
		})
		var result map[string]any
		if err := json.Unmarshal([]byte(stdout), &result); err != nil {
			t.Fatal(err)
		}
		warnings, ok := result["warnings"].([]any)
		if !ok || len(warnings) != 1 || warnings[0] != warning || stderr != "warning: "+warning+"\n" {
			t.Fatalf("%s: stdout %q stderr %q", args[0], stdout, stderr)
		}
		if args[0] == "validate" && result["valid"] != true {
			t.Fatalf("result: %v", result)
		}
		if args[0] == "apply" && result["revision"] == "" {
			t.Fatalf("result: %v", result)
		}
	}
}
