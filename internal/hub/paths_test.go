package hub

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestRelStateAndAbsState(t *testing.T) {
	stateDir := t.TempDir()
	h := &Hub{stateDir: stateDir}

	wantAbs := filepath.Join(stateDir, "artifacts", "t_0001", "implement.log")
	gotRel, err := h.relState(wantAbs)
	if err != nil {
		t.Fatalf("relState(%q): %v", wantAbs, err)
	}
	if gotRel != "artifacts/t_0001/implement.log" {
		t.Fatalf("relState = %q, want artifacts/t_0001/implement.log", gotRel)
	}

	gotAbs, err := h.absState(gotRel)
	if err != nil {
		t.Fatalf("absState(%q): %v", gotRel, err)
	}
	if gotAbs != wantAbs {
		t.Fatalf("absState = %q, want %q", gotAbs, wantAbs)
	}

	outside := filepath.Join(filepath.Dir(stateDir), "outside.log")
	for _, bad := range []string{"", stateDir, outside, filepath.Join(stateDir, "..", "escape.log")} {
		if rel, err := h.relState(bad); err == nil {
			t.Errorf("relState(%q) = %q, want error", bad, rel)
		}
	}

	for _, bad := range []string{"", ".", "..", "../escape", "artifacts/../other", "artifacts/t_0001/../../escape", wantAbs, "/etc/passwd", `\etc\passwd`} {
		if abs, err := h.absState(bad); err == nil {
			t.Errorf("absState(%q) = %q, want error", bad, abs)
		}
	}

	empty := &Hub{}
	if _, err := empty.relState(wantAbs); err == nil {
		t.Error("relState with empty stateDir succeeded")
	}
	if _, err := empty.absState("artifacts/t_0001/implement.log"); err == nil {
		t.Error("absState with empty stateDir succeeded")
	}
}

func TestPrivatePathsLeaveTheTaskItsOwn(t *testing.T) {
	state := t.TempDir()
	for _, name := range []string{"state.sqlite", "state.sqlite-wal", "state.sqlite.v10.bak", "daemon.lock"} {
		if err := os.WriteFile(filepath.Join(state, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(t.TempDir(), "state")
	if err := os.Symlink(state, link); err != nil {
		t.Fatal(err)
	}
	state, err := filepath.EvalSymlinks(state)
	if err != nil {
		t.Fatal(err)
	}
	deny, allow, err := (&Hub{stateDir: link}).privatePaths("t_0001")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, name := range []string{"state.sqlite", "state.sqlite-wal", "state.sqlite.v10.bak", "operator.token", "tokens", "mail", "webhooks", "deliveries", "artifacts", "workspaces"} {
		want = append(want, filepath.Join(state, name))
	}
	if !slices.Equal(deny, want) {
		t.Errorf("deny = %q, want %q", deny, want)
	}
	if own := []string{filepath.Join(state, "artifacts", "t_0001"), filepath.Join(state, "workspaces", "t_0001")}; !slices.Equal(allow, own) {
		t.Errorf("allow = %q, want %q", allow, own)
	}
}
