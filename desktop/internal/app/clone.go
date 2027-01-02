package app

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	cloneTimeout = 30 * time.Minute
	// cloneGrace is how long Git has to remove what it left after it is told to stop.
	cloneGrace = 10 * time.Second
)

// shortRemote is the short SSH form, such as git@github.com:owner/app.git. A second colon would
// name a program for Git to run.
var shortRemote = regexp.MustCompile(`^(?:[A-Za-z0-9_][A-Za-z0-9_.-]*@)?[A-Za-z0-9][A-Za-z0-9.-]*:[^:\s]\S*$`)

// parseRemote returns the address to clone and the name of its folder. Only HTTPS and SSH are
// taken: the other forms that Git knows can read local files or run programs.
func parseRemote(raw string) (remote, name string, err error) {
	invalid := projectError("PROJECT_URL_INVALID", "the address must be https://, ssh:// or user@host:path")
	var repositoryPath string
	if scheme, _, ok := strings.Cut(raw, "://"); ok {
		address, err := url.Parse(raw)
		if err != nil || address.Hostname() == "" || strings.HasPrefix(address.Hostname(), "-") {
			return "", "", invalid
		}
		// Git would keep the password in the repository, where agents can read it.
		if _, has := address.User.Password(); has {
			return "", "", projectError("PROJECT_URL_CREDENTIALS", "the address holds a password or a token")
		}
		switch strings.ToLower(scheme) {
		case "https":
			// The name of a user can be a token too, and Git does not need it.
			address.User = nil
		case "ssh":
		default:
			return "", "", invalid
		}
		address.RawQuery, address.Fragment = "", ""
		remote, repositoryPath = address.String(), address.Path
	} else {
		if !shortRemote.MatchString(raw) {
			return "", "", invalid
		}
		remote = raw
		_, repositoryPath, _ = strings.Cut(raw, ":")
	}
	name = strings.TrimSuffix(path.Base(path.Clean("/"+repositoryPath)), ".git")
	if name == "" || name == "/" || name == "." || name == ".." {
		return "", "", invalid
	}
	return remote, name, nil
}

// cloneTarget returns the address to clone and the new folder of parent that it goes to.
func cloneTarget(raw, parent string) (remote, target string, err error) {
	remote, name, err := parseRemote(raw)
	if err != nil {
		return "", "", err
	}
	if _, err := statFolder(parent); err != nil {
		return "", "", err
	}
	target = filepath.Join(parent, name)
	if _, err := os.Lstat(target); err == nil {
		return "", "", projectError("PROJECT_EXISTS", target+" already exists")
	}
	return remote, target, nil
}

// cloneProject clones remote into target with the access to Git that this computer already has.
// Nothing is left behind when it fails.
func cloneProject(ctx context.Context, remote, target string) error {
	if err := requireGit(ctx); err != nil {
		return err
	}
	// The folder gets its name only when it is complete.
	work, err := os.MkdirTemp(filepath.Dir(target), ".goworker-clone-")
	if err != nil {
		return projectError("PROJECT_NOT_WRITABLE", err.Error())
	}
	defer func() { _ = os.RemoveAll(work) }()
	clone := filepath.Join(work, "clone")
	if out, err := gitClone(ctx, remote, clone); err != nil {
		if ctx.Err() != nil {
			return projectError("PROJECT_CLONE_STOPPED", ctx.Err().Error())
		}
		return cloneError(out, err)
	}
	if err := verifyCommit(ctx, clone); err != nil {
		return projectError("PROJECT_NO_COMMITS", remote+" has no commits yet")
	}
	// Renaming would replace an empty folder that appeared meanwhile, which loses nothing.
	if err := os.Rename(clone, target); err != nil {
		return projectError("PROJECT_NOT_WRITABLE", err.Error())
	}
	return nil
}

// gitClone runs git clone where nobody can answer a question, and returns what it said.
func gitClone(ctx context.Context, remote, dir string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "clone", "--quiet", "--", remote, dir)
	cmd.Env = append(os.Environ(), "LC_ALL=C", "GIT_ALLOW_PROTOCOL=https:ssh",
		"GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "SSH_ASKPASS_REQUIRE=never")
	configured := exec.CommandContext(ctx, "git", "config", "--get", "core.sshCommand").Run() == nil
	if !configured && os.Getenv("GIT_SSH_COMMAND") == "" {
		// The first connection keeps the key of the server, and a later change is refused.
		cmd.Env = append(cmd.Env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes -o StrictHostKeyChecking=accept-new -o ConnectTimeout=20")
	}
	// Git stops the programs that it started when it is asked to end, not when it is killed.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = cloneGrace
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// cloneError says in a code why Git could not clone. The order matters: after any failure of SSH,
// Git also says that it could not read the repository.
func cloneError(out string, err error) error {
	for _, reason := range []struct {
		code  string
		words []string
	}{
		{"PROJECT_NO_SSH", []string{"cannot run ssh", "ssh: not found", "ssh: command not found"}},
		{"PROJECT_HOST_CHANGED", []string{"Host key verification failed"}},
		{"PROJECT_UNREACHABLE", []string{"Could not resolve host", "Connection refused", "Connection timed out", "Operation timed out", "Failed to connect", "No route to host", "Network is unreachable"}},
		{"PROJECT_NO_ACCESS", []string{"Permission denied (", "could not read Username", "could not read Password", "Authentication failed", "Repository not found", "' not found", "The requested URL returned error: 403", "Could not read from remote repository"}},
	} {
		for _, words := range reason.words {
			if strings.Contains(out, words) {
				return projectError(reason.code, out)
			}
		}
	}
	if out == "" {
		out = err.Error()
	}
	return projectError("PROJECT_CLONE_FAILED", out)
}

// clones are the clones that the page started. Each one goes on by itself and the page asks how it
// goes, because a server gives up on an answer that takes long.
type clones struct {
	mu   sync.Mutex
	last int
	jobs map[string]*cloneJob
}

type cloneJob struct {
	cancel context.CancelFunc
	view   cloneView
	err    error
}

// cloneView is what the page sees of a clone. Path is set when it ends well.
type cloneView struct {
	ID      string `json:"id"`
	Running bool   `json:"running"`
	Path    string `json:"path,omitempty"`
}

// start clones remote into target and does not wait for it.
func (c *clones) start(remote, target string) cloneView {
	ctx, cancel := context.WithTimeout(context.Background(), cloneTimeout)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.last++
	job := &cloneJob{cancel: cancel, view: cloneView{ID: strconv.Itoa(c.last), Running: true}}
	c.jobs[job.view.ID] = job
	go func() {
		defer cancel()
		err := cloneProject(ctx, remote, target)
		c.mu.Lock()
		defer c.mu.Unlock()
		job.view.Running, job.err = false, err
		if err == nil {
			job.view.Path = target
		}
	}()
	return job.view
}

// find returns how a clone goes, or why it failed. With stop it also ends one that is running.
func (c *clones) find(id string, stop bool) (cloneView, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	job, ok := c.jobs[id]
	if !ok {
		return cloneView{}, &apiError{status: http.StatusNotFound, Code: "NOT_FOUND", Message: "no clone " + id}
	}
	if stop {
		job.cancel()
	}
	return job.view, job.err
}

// handleClone registers the routes that bring a repository to this computer.
func handleClone(mux *http.ServeMux) {
	running := &clones{jobs: map[string]*cloneJob{}}
	mux.HandleFunc("POST /project/clones", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			URL    string `json:"url"`
			Folder string `json:"folder"`
		}
		if !decodeJSON(w, r, &req, 8<<10) {
			return
		}
		remote, target, err := cloneTarget(strings.TrimSpace(req.URL), strings.TrimSpace(req.Folder))
		if err != nil {
			writeResult(w, nil, err)
			return
		}
		writeJSON(w, http.StatusOK, running.start(remote, target))
	})
	mux.HandleFunc("GET /project/clones/{id}", func(w http.ResponseWriter, r *http.Request) {
		view, err := running.find(r.PathValue("id"), false)
		writeResult(w, view, err)
	})
	mux.HandleFunc("POST /project/clones/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		view, err := running.find(r.PathValue("id"), true)
		writeResult(w, view, err)
	})
}
