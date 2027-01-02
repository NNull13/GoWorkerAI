package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client/repository"
)

// newRepository creates a Git repository with one commit that holds files.
func newRepository(t *testing.T, name string, files ...string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root = filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Join(root, "pkg"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if err := os.WriteFile(filepath.Join(root, file), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "-A"},
		{"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-q", "--allow-empty", "-m", "initial"},
	} {
		if out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	return root
}

func postProject(t *testing.T, h http.Handler, path, body string) (int, string) {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body)))
	return w.Code, w.Body.String()
}

func TestInspectProjectWithoutGit(t *testing.T) {
	root := newRepository(t, "app")
	tests := []struct{ name, git string }{
		{"no program", ""},
		{"a Mac without the developer tools", "#!/bin/sh\necho 'xcode-select: note: No developer tools were found' >&2\nexit 1\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bin := t.TempDir()
			if tt.git != "" {
				if err := os.WriteFile(filepath.Join(bin, "git"), []byte(tt.git), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", bin)
			if _, err := inspectProject(t.Context(), root); codeOf(err) != "PROJECT_NO_GIT" {
				t.Fatalf("inspectProject = %v, want PROJECT_NO_GIT", err)
			}
		})
	}
}

func TestInspectProject(t *testing.T) {
	t.Parallel()
	detected := newRepository(t, "My App", "go.mod")
	plain := newRepository(t, "plain")
	empty := t.TempDir()
	if out, err := exec.CommandContext(t.Context(), "git", "-C", empty, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	languages, _ := repository.Languages(plain)
	tests := []struct {
		name     string
		path     string
		want     projectInfo
		wantCode string
	}{
		{name: "repository root", path: detected, want: projectInfo{Root: detected, Name: "My-App", Language: "go", Languages: languages}},
		{name: "subfolder", path: filepath.Join(detected, "pkg"), want: projectInfo{Root: detected, Name: "My-App", Subfolder: true, Language: "go", Languages: languages}},
		{name: "surrounding spaces and slash", path: " " + detected + "/ ", want: projectInfo{Root: detected, Name: "My-App", Language: "go", Languages: languages}},
		{name: "unknown language", path: plain, want: projectInfo{Root: plain, Name: "plain", Languages: languages}},
		{name: "not a repository", path: t.TempDir(), wantCode: "PROJECT_NOT_REPOSITORY"},
		{name: "no commits", path: empty, wantCode: "PROJECT_NO_COMMITS"},
		{name: "missing path", path: filepath.Join(detected, "missing"), wantCode: "PROJECT_NOT_FOUND"},
		{name: "a file", path: filepath.Join(detected, "go.mod"), wantCode: "PROJECT_NOT_DIRECTORY"},
		{name: "relative path", path: "relative/path", wantCode: "PROJECT_PATH_RELATIVE"},
		{name: "empty path", path: "", wantCode: "PROJECT_PATH_RELATIVE"},
	}
	h := NewAssetHandler(http.NotFoundHandler(), nil, Native{})
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			body, err := json.Marshal(map[string]string{"path": tt.path})
			if err != nil {
				t.Fatal(err)
			}
			status, got := postProject(t, h, "/project/inspect", string(body))
			if tt.wantCode != "" {
				if status != http.StatusBadRequest || !strings.Contains(got, `"code":"`+tt.wantCode+`"`) {
					t.Fatalf("inspect = %d %s, want %s", status, got, tt.wantCode)
				}
				return
			}
			var info projectInfo
			if err := json.Unmarshal([]byte(got), &info); status != http.StatusOK || err != nil {
				t.Fatalf("inspect = %d %s: %v", status, got, err)
			}
			if !reflect.DeepEqual(info, tt.want) {
				t.Fatalf("inspect = %+v, want %+v", info, tt.want)
			}
		})
	}
}

func TestListFolders(t *testing.T) {
	root := newRepository(t, "api", "go.mod")
	base := filepath.Dir(root)
	for _, dir := range []string{"notes", ".cache"} {
		if err := os.Mkdir(filepath.Join(base, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(base, "file.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"linked": root, "broken": filepath.Join(base, "gone")} {
		if err := os.Symlink(target, filepath.Join(base, link)); err != nil {
			t.Fatal(err)
		}
	}
	inBase := folderList{Path: base, Parent: filepath.Dir(base), Folders: []folder{
		{Name: "api", Path: root, Repository: true},
		{Name: "linked", Path: filepath.Join(base, "linked"), Repository: true},
		{Name: "notes", Path: filepath.Join(base, "notes")},
	}}
	tests := []struct {
		name     string
		path     string
		home     string
		want     folderList
		wantCode string
	}{
		{name: "folders, links and repositories", path: base + "/", want: inBase},
		{name: "a repository", path: root, want: folderList{Path: root, Parent: base, Repository: true, Folders: []folder{{Name: "pkg", Path: filepath.Join(root, "pkg")}}}},
		{name: "an empty folder", path: filepath.Join(base, "notes"), want: folderList{Path: filepath.Join(base, "notes"), Parent: base, Folders: []folder{}}},
		{name: "starts at home", home: base, want: inBase},
		{name: "missing", path: filepath.Join(base, "gone"), wantCode: "PROJECT_NOT_FOUND"},
		{name: "a file", path: filepath.Join(base, "file.txt"), wantCode: "PROJECT_NOT_DIRECTORY"},
		{name: "relative", path: "api", wantCode: "PROJECT_PATH_RELATIVE"},
	}
	h := NewAssetHandler(http.NotFoundHandler(), nil, Native{})
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HOME", tt.home)
			body, err := json.Marshal(map[string]string{"path": tt.path})
			if err != nil {
				t.Fatal(err)
			}
			status, got := postProject(t, h, "/project/folders", string(body))
			if tt.wantCode != "" {
				if status != http.StatusBadRequest || !strings.Contains(got, `"code":"`+tt.wantCode+`"`) {
					t.Fatalf("folders = %d %s, want %s", status, got, tt.wantCode)
				}
				return
			}
			var list folderList
			if err := json.Unmarshal([]byte(got), &list); status != http.StatusOK || err != nil {
				t.Fatalf("folders = %d %s: %v", status, got, err)
			}
			if !reflect.DeepEqual(list, tt.want) {
				t.Fatalf("folders = %+v, want %+v", list, tt.want)
			}
		})
	}
}

// Without a home folder, as a service of the system may run, the list starts at the top.
func TestListFoldersWithoutHome(t *testing.T) {
	for _, home := range []string{"", filepath.Join(t.TempDir(), "gone")} {
		t.Setenv("HOME", home)
		list, err := listFolders("")
		if err != nil || list.Path != "/" || list.Parent != "" {
			t.Fatalf("HOME=%q: list = %q in %q, %v", home, list.Path, list.Parent, err)
		}
	}
}

func TestChooseProjectFolder(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		choose     func() ([]string, error)
		wantStatus int
		want       string
	}{
		{name: "chosen", choose: func() ([]string, error) { return []string{"/work/app", "/work/web"}, nil }, wantStatus: http.StatusOK, want: `"paths":["/work/app","/work/web"]`},
		{name: "cancelled", choose: func() ([]string, error) { return nil, nil }, wantStatus: http.StatusOK, want: `"paths":[]`},
		{name: "dialog failed", choose: func() ([]string, error) { return nil, errors.New("no display") }, wantStatus: http.StatusInternalServerError, want: "DIALOG_UNAVAILABLE"},
		{name: "no dialog", wantStatus: http.StatusInternalServerError, want: "DIALOG_UNAVAILABLE"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			status, got := postProject(t, NewAssetHandler(http.NotFoundHandler(), nil, Native{ChooseFolders: tt.choose}), "/project/choose", "")
			if status != tt.wantStatus || !strings.Contains(got, tt.want) {
				t.Fatalf("choose = %d %s, want %d %s", status, got, tt.wantStatus, tt.want)
			}
		})
	}
}
