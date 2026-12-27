package statedir

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
)

func TestRelativeAndAbsolute(t *testing.T) {
	stateDir := t.TempDir()
	d := New(stateDir, "")

	wantAbs := filepath.Join(stateDir, "artifacts", "t_0001", "implement.log")
	gotRel, err := d.Relative(wantAbs)
	if err != nil {
		t.Fatalf("Relative(%q): %v", wantAbs, err)
	}
	if gotRel != "artifacts/t_0001/implement.log" {
		t.Fatalf("Relative = %q, want artifacts/t_0001/implement.log", gotRel)
	}

	gotAbs, err := d.Absolute(gotRel)
	if err != nil {
		t.Fatalf("Absolute(%q): %v", gotRel, err)
	}
	if gotAbs != wantAbs {
		t.Fatalf("Absolute = %q, want %q", gotAbs, wantAbs)
	}

	outside := filepath.Join(filepath.Dir(stateDir), "outside.log")
	for _, bad := range []string{"", stateDir, outside, filepath.Join(stateDir, "..", "escape.log")} {
		if rel, err := d.Relative(bad); err == nil {
			t.Errorf("Relative(%q) = %q, want error", bad, rel)
		}
	}

	for _, bad := range []string{"", ".", "..", "../escape", "artifacts/../other", "artifacts/t_0001/../../escape", wantAbs, "/etc/passwd", `\etc\passwd`} {
		if abs, err := d.Absolute(bad); err == nil {
			t.Errorf("Absolute(%q) = %q, want error", bad, abs)
		}
	}

	empty := Dir{}
	if _, err := empty.Relative(wantAbs); err == nil {
		t.Error("Relative with empty stateDir succeeded")
	}
	if _, err := empty.Absolute("artifacts/t_0001/implement.log"); err == nil {
		t.Error("Absolute with empty stateDir succeeded")
	}
}

func TestPrivateLeavesTheTaskItsOwn(t *testing.T) {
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
	deny, allow, err := New(link, "").Private("t_0001")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, name := range []string{"state.sqlite", "state.sqlite-wal", "state.sqlite.v10.bak", "operator.token", "tokens", "mail", "webhooks", "deliveries", "secrets", "tools", "artifacts", "workspaces"} {
		want = append(want, filepath.Join(state, name))
	}
	if !slices.Equal(deny, want) {
		t.Errorf("deny = %q, want %q", deny, want)
	}
	if own := []string{filepath.Join(state, "artifacts", "t_0001"), filepath.Join(state, "workspaces", "t_0001")}; !slices.Equal(allow, own) {
		t.Errorf("allow = %q, want %q", allow, own)
	}
}

// Every part of the state directory that this package names is either kept from
// the agents or on the list of what they may read.
func TestPrivateKnowsEveryPart(t *testing.T) {
	d := New(t.TempDir(), "")
	deny, _, err := d.Private("t_0001")
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(d.Root)
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile("statedir.go")
	if err != nil {
		t.Fatal(err)
	}
	parts := regexp.MustCompile(`(?m)^\t\w+ += "([a-z-]+)"$`).FindAllStringSubmatch(string(source), -1)
	if len(parts) < 9 {
		t.Fatalf("found only the parts %q", parts)
	}
	for _, part := range parts {
		if name := part[1]; name != BuildCacheDir && !slices.Contains(deny, filepath.Join(root, name)) {
			t.Errorf("agents can read %s", name)
		}
	}
}

func TestBuildCacheIsPerProjectAndReal(t *testing.T) {
	state := t.TempDir()
	link := filepath.Join(t.TempDir(), "state")
	if err := os.Symlink(state, link); err != nil {
		t.Fatal(err)
	}
	state, err := filepath.EvalSymlinks(state)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		dir, err := New(link, "").BuildCache("api")
		if want := filepath.Join(state, "build-cache", "api"); err != nil || dir != want {
			t.Fatalf("BuildCache = %q, %v; want %q", dir, err, want)
		}
		if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("cache directory: %v, %v", info, err)
		}
	}
}
