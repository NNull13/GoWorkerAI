//go:build unix

package git

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestReadOnlyStep(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), New()
	project, path, artifacts := repo(t), filepath.Join(t.TempDir(), "t_0001"), t.TempDir()
	if _, err := w.Ensure(ctx, project, path, "", ""); err != nil {
		t.Fatal(err)
	}
	base, err := w.Base(ctx, project, path, artifacts)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(path, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(wantStep string, want ...string) {
		t.Helper()
		step, files, err := w.CheckReadOnly(ctx, project, path, artifacts, base)
		if err != nil || step != wantStep || !slices.Equal(files, want) {
			t.Fatalf("step = %q, files = %q, error = %v, want %q and %q", step, files, err, wantStep, want)
		}
	}
	write("earlier", "earlier work\n")
	if err := w.BeginReadOnly(ctx, project, path, artifacts, base, "review"); err != nil {
		t.Fatal(err)
	}
	check("review")
	check("") // The step is no longer pending.

	if err := w.BeginReadOnly(ctx, project, path, artifacts, base, "review"); err != nil {
		t.Fatal(err)
	}
	write("earlier", "overwritten\n")
	write("intrusion", "x\n")
	check("review", "earlier", "intrusion")
	check("review", "earlier", "intrusion")

	patch, err := w.PartialWork(ctx, project, path, artifacts, base)
	if err != nil || !strings.Contains(string(patch), "+earlier work") || strings.Contains(string(patch), "intrusion") {
		t.Errorf("partial work = %q, error = %v", patch, err)
	}
	_, commit, err := w.RecoverCommit(ctx, project, path, artifacts, "goworker/t_0001-recovered")
	if err != nil {
		t.Fatal(err)
	}
	if names := gitIn(t, project, "diff", "--name-only", base, commit); strings.TrimSpace(names) != "earlier" {
		t.Errorf("recovered files = %q", names)
	}
}
