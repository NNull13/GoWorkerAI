package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func codeOf(err error) string {
	if failure, ok := errors.AsType[*apiError](err); ok {
		return failure.Code
	}
	return ""
}

func TestParseRemote(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, raw, remote, folder, wantCode string
	}{
		{name: "https", raw: "https://github.com/owner/app.git", remote: "https://github.com/owner/app.git", folder: "app"},
		{name: "from the browser", raw: "https://github.com/owner/app/?tab=readme#top", remote: "https://github.com/owner/app/", folder: "app"},
		{name: "the user of an https address goes", raw: "https://ghp_token@github.com/owner/app", remote: "https://github.com/owner/app", folder: "app"},
		{name: "ssh", raw: "ssh://git@host.test:2222/owner/app.git", remote: "ssh://git@host.test:2222/owner/app.git", folder: "app"},
		{name: "short ssh", raw: "git@github.com:owner/my.app.git", remote: "git@github.com:owner/my.app.git", folder: "my.app"},
		{name: "alias of ssh", raw: "work:app", remote: "work:app", folder: "app"},
		{name: "password", raw: "https://me:token@github.com/owner/app", wantCode: "PROJECT_URL_CREDENTIALS"},
		{name: "http", raw: "http://github.com/owner/app", wantCode: "PROJECT_URL_INVALID"},
		{name: "local file", raw: "file:///work/app", wantCode: "PROJECT_URL_INVALID"},
		{name: "local path", raw: "/work/app", wantCode: "PROJECT_URL_INVALID"},
		{name: "a program", raw: "ext::sh -c id", wantCode: "PROJECT_URL_INVALID"},
		{name: "a program without spaces", raw: "ext::id", wantCode: "PROJECT_URL_INVALID"},
		{name: "an option", raw: "--upload-pack=id:x", wantCode: "PROJECT_URL_INVALID"},
		{name: "an option as host", raw: "ssh://-oProxyCommand=id/app", wantCode: "PROJECT_URL_INVALID"},
		{name: "no repository", raw: "https://github.com/", wantCode: "PROJECT_URL_INVALID"},
		{name: "only the suffix", raw: "https://github.com/.git", wantCode: "PROJECT_URL_INVALID"},
		{name: "goes up", raw: "git@github.com:..", wantCode: "PROJECT_URL_INVALID"},
		{name: "empty", wantCode: "PROJECT_URL_INVALID"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			remote, folder, err := parseRemote(tt.raw)
			if remote != tt.remote || folder != tt.folder || codeOf(err) != tt.wantCode {
				t.Fatalf("parseRemote = %q, %q, %v; want %q, %q, %q", remote, folder, err, tt.remote, tt.folder, tt.wantCode)
			}
		})
	}
}

func TestCloneError(t *testing.T) {
	t.Parallel()
	const after = "\nfatal: Could not read from remote repository."
	tests := []struct{ name, out, want string }{
		{"no ssh", "error: cannot run ssh: No such file or directory\nfatal: unable to fork", "PROJECT_NO_SSH"},
		{"another host key", "Host key verification failed." + after, "PROJECT_HOST_CHANGED"},
		{"unknown host, ssh", "ssh: Could not resolve hostname x.test: Name or service not known" + after, "PROJECT_UNREACHABLE"},
		{"unknown host, https", "fatal: unable to access 'https://x.test/a/': Could not resolve host: x.test", "PROJECT_UNREACHABLE"},
		{"key refused", "git@github.com: Permission denied (publickey)." + after, "PROJECT_NO_ACCESS"},
		{"private, https", "fatal: could not read Username for 'https://github.com': terminal prompts disabled", "PROJECT_NO_ACCESS"},
		{"missing, https", "fatal: repository 'https://x.test/a/' not found", "PROJECT_NO_ACCESS"},
		{"anything else", "fatal: early EOF", "PROJECT_CLONE_FAILED"},
		{"no words", "", "PROJECT_CLONE_FAILED"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if err := cloneError(tt.out, errors.New("exit status 128")); codeOf(err) != tt.want {
				t.Fatalf("cloneError = %v, want %s", err, tt.want)
			}
		})
	}
}

// useSSH puts a script in place of ssh. The last of its arguments is what Git asks the server to run.
func useSSH(t *testing.T, script string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "ssh")
	if err := os.WriteFile(file, []byte("#!/bin/sh\n[ \"$1\" = -G ] && exit 1\nfor last; do :; done\n"+script+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_SSH_COMMAND", file)
}

// runClone clones over the routes of the page and returns its last answer.
func runClone(t *testing.T, h http.Handler, address, folder string, cancel bool) (int, string) {
	t.Helper()
	body, err := json.Marshal(map[string]string{"url": address, "folder": folder})
	if err != nil {
		t.Fatal(err)
	}
	status, got := postProject(t, h, "/project/clones", string(body))
	var view cloneView
	if status != http.StatusOK {
		return status, got
	}
	if err := json.Unmarshal([]byte(got), &view); err != nil || !view.Running {
		t.Fatalf("start = %s, %v, want a running clone", got, err)
	}
	if cancel {
		if status, got = postProject(t, h, "/project/clones/"+view.ID+"/cancel", ""); status != http.StatusOK {
			t.Fatalf("cancel = %d %s", status, got)
		}
	}
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/project/clones/"+view.ID, nil))
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"running":true`) {
			return w.Code, w.Body.String()
		}
	}
	t.Fatal("the clone did not end")
	return 0, ""
}

func TestCloneProject(t *testing.T) {
	source := newRepository(t, "app", "go.mod")
	bare := filepath.Join(t.TempDir(), "empty")
	if out, err := exec.CommandContext(t.Context(), "git", "init", "-q", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	const serve = `sh -c "$last"`
	tests := []struct {
		name, ssh, address string
		folder             string
		cancel             bool
		wantCode           string
	}{
		{name: "cloned", ssh: serve, address: "git@host.test:" + source},
		{name: "no access", ssh: "echo 'Permission denied (publickey).' >&2; exit 255", address: "git@host.test:owner/app", wantCode: "PROJECT_NO_ACCESS"},
		{name: "no commits", ssh: serve, address: "git@host.test:" + bare, wantCode: "PROJECT_NO_COMMITS"},
		{name: "stopped", ssh: "exec sleep 60", address: "git@host.test:owner/app", cancel: true, wantCode: "PROJECT_CLONE_STOPPED"},
		{name: "wrong address", ssh: serve, address: source, wantCode: "PROJECT_URL_INVALID"},
		{name: "missing folder", ssh: serve, address: "git@host.test:" + source, folder: "/nowhere/at/all", wantCode: "PROJECT_NOT_FOUND"},
		{name: "name in use", ssh: serve, address: "git@host.test:" + source, folder: filepath.Dir(source), wantCode: "PROJECT_EXISTS"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			useSSH(t, tt.ssh)
			dir := t.TempDir()
			folder := tt.folder
			if folder == "" {
				folder = dir
			}
			status, got := runClone(t, NewAssetHandler(http.NotFoundHandler(), nil, Native{}), tt.address, folder, tt.cancel)
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantCode != "" {
				if status == http.StatusOK || !strings.Contains(got, `"code":"`+tt.wantCode+`"`) || len(entries) != 0 {
					t.Fatalf("clone = %d %s, left %v, want %s and nothing left", status, got, entries, tt.wantCode)
				}
				return
			}
			target := filepath.Join(dir, "app")
			if status != http.StatusOK || !strings.Contains(got, `"path":"`+target+`"`) || len(entries) != 1 {
				t.Fatalf("clone = %d %s, left %v, want only %s", status, got, entries, target)
			}
			if info, err := inspectProject(t.Context(), target); err != nil || info.Language != "go" {
				t.Fatalf("the clone is not a project: %+v, %v", info, err)
			}
		})
	}
}

func TestCloneFolderNotWritable(t *testing.T) {
	t.Parallel()
	err := cloneProject(context.Background(), "git@host.test:app", filepath.Join(t.TempDir(), "gone", "app"))
	if codeOf(err) != "PROJECT_NOT_WRITABLE" {
		t.Fatalf("clone = %v, want PROJECT_NOT_WRITABLE", err)
	}
}

func TestUnknownClone(t *testing.T) {
	t.Parallel()
	status, got := postProject(t, NewAssetHandler(http.NotFoundHandler(), nil, Native{}), "/project/clones/9/cancel", "")
	if status != http.StatusNotFound {
		t.Fatalf("cancel = %d %s, want 404", status, got)
	}
}
