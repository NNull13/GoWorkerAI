package hub

import (
	"path/filepath"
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
