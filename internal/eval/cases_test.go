package eval

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// writeFiles writes files, given by path below dir.
func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCases(t *testing.T) {
	t.Parallel()
	const valid = "name: one\ninput: issue\ncheck: go test ./...\ntimeout: 2m\n"
	for _, tt := range []struct {
		name    string
		files   map[string]string
		want    Case
		wantErr string
	}{
		{
			name:  "defaults",
			files: map[string]string{"a/case.yaml": valid, "README.md": "not a case"},
			want:  Case{Name: "one", Input: "issue", Check: "go test ./...", Timeout: "2m", Expect: ExpectDeliver, timeout: 2 * time.Minute},
		},
		{
			name:  "hidden tests",
			files: map[string]string{"a/case.yaml": valid + "hidden_check: sh h.sh\nexpect: either\nmax_parallel: 3\n", "a/_hidden/h.sh": ""},
			want: Case{
				Name: "one", Input: "issue", Check: "go test ./...", HiddenCheck: "sh h.sh", Timeout: "2m",
				Expect: ExpectEither, MaxParallel: 3, timeout: 2 * time.Minute, hidden: true,
			},
		},
		{name: "no name", files: map[string]string{"a/case.yaml": strings.Replace(valid, "one", "", 1)}, wantErr: "invalid case"},
		{name: "blank check", files: map[string]string{"a/case.yaml": strings.Replace(valid, "go test ./...", `" "`, 1)}, wantErr: "invalid case"},
		{name: "bad timeout", files: map[string]string{"a/case.yaml": strings.Replace(valid, "2m", "-1s", 1)}, wantErr: "invalid timeout"},
		{name: "bad expect", files: map[string]string{"a/case.yaml": valid + "expect: win\n"}, wantErr: `invalid expect "win"`},
		{name: "hidden check alone", files: map[string]string{"a/case.yaml": valid + "hidden_check: true\n"}, wantErr: "needs a _hidden directory"},
		{name: "hidden file", files: map[string]string{"a/case.yaml": valid, "a/_hidden": ""}, wantErr: "not a directory"},
		{
			name:  "change of somebody else",
			files: map[string]string{"a/case.yaml": valid, "a/_upstream/x.txt": ""},
			want: Case{
				Name: "one", Input: "issue", Check: "go test ./...", Timeout: "2m", Expect: ExpectDeliver,
				timeout: 2 * time.Minute, upstream: true,
			},
		},
		{name: "upstream file", files: map[string]string{"a/case.yaml": valid, "a/_upstream": ""}, wantErr: "_upstream in"},
		{name: "same name", files: map[string]string{"a/case.yaml": valid, "b/case.yaml": valid}, wantErr: "both named one"},
		{name: "no file", files: map[string]string{"a/task.md": ""}, wantErr: "case.yaml"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeFiles(t, dir, tt.files)
			cases, err := Cases(dir)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			tt.want.dir = filepath.Join(dir, "a")
			if len(cases) != 1 || cases[0] != tt.want {
				t.Fatalf("cases = %+v, want %+v", cases, tt.want)
			}
		})
	}
}

func TestHiddenArgvDefaultsToTheCheck(t *testing.T) {
	t.Parallel()
	c := Case{Check: "go  test ./..."}
	if got := c.HiddenArgv(); !slices.Equal(got, []string{"go", "test", "./..."}) {
		t.Errorf("without hidden_check = %q", got)
	}
	c.HiddenCheck = "sh hidden.sh"
	if got := c.HiddenArgv(); !slices.Equal(got, []string{"sh", "hidden.sh"}) {
		t.Errorf("with hidden_check = %q", got)
	}
}

func TestCopyRepoLeavesTheHiddenFilesOut(t *testing.T) {
	t.Parallel()
	dir, dst := t.TempDir(), filepath.Join(t.TempDir(), "repo")
	writeFiles(t, dir, map[string]string{"repo/sub/a.txt": "a", "repo/run.sh": "", "_hidden/h.txt": "h", "_solution/s.txt": "s"})
	if err := os.Chmod(filepath.Join(dir, "repo", "run.sh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CopyRepo(Case{dir: dir}, dst); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dst)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Name() != "run.sh" || entries[1].Name() != "sub" {
		t.Errorf("copied %v", entries)
	}
	if info, err := os.Stat(filepath.Join(dst, "run.sh")); err != nil || info.Mode().Perm()&0o100 == 0 {
		t.Errorf("run.sh is not executable: %v, %v", info, err)
	}
}

// The work of an agent may hold links where the hidden files go.
func TestAddHiddenNeverWritesOutside(t *testing.T) {
	t.Parallel()
	dir, dst, outside := t.TempDir(), t.TempDir(), t.TempDir()
	writeFiles(t, dir, map[string]string{"_hidden/file.txt": "hidden", "_hidden/sub/deep.txt": "hidden"})
	writeFiles(t, outside, map[string]string{"file.txt": "mine"})
	if err := os.Symlink(filepath.Join(outside, "file.txt"), filepath.Join(dst, "file.txt")); err != nil {
		t.Fatal(err)
	}
	c := Case{dir: dir}
	if err := AddHidden(c, dst); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(dst, "file.txt")); err != nil || string(data) != "hidden" {
		t.Errorf("file.txt = %q, %v", data, err)
	}
	if err := os.RemoveAll(filepath.Join(dst, "sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dst, "sub")); err != nil {
		t.Fatal(err)
	}
	if err := AddHidden(c, dst); err == nil {
		t.Error("wrote through a linked directory")
	}
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(outside, "file.txt")); err != nil || string(data) != "mine" || len(entries) != 1 {
		t.Errorf("outside changed: %v, %q, %v", entries, data, err)
	}
}
