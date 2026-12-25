package app

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client/repository"
)

// projectInfo is what the first run proposes for a chosen folder.
type projectInfo struct {
	Root string `json:"root"`
	Name string `json:"name"`
	// Subfolder is true when the chosen folder is inside Root, not Root itself.
	Subfolder bool `json:"subfolder"`
	// Setup installs what a new checkout does not have; empty when nothing tells
	// that the project needs it.
	Setup []string     `json:"setup,omitempty"`
	Check projectCheck `json:"check"`
}

type projectCheck struct {
	Argv     []string `json:"argv"`
	Detected bool     `json:"detected"`
}

// inspectProject describes the Git repository that contains dir. A new task
// starts from a commit, so a repository without one is refused.
func inspectProject(ctx context.Context, dir string) (projectInfo, error) {
	if !filepath.IsAbs(dir) {
		return projectInfo{}, projectError("PROJECT_PATH_RELATIVE", "the folder path must be absolute")
	}
	info, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return projectInfo{}, projectError("PROJECT_NOT_FOUND", err.Error())
	}
	if err != nil {
		return projectInfo{}, projectError("PROJECT_UNREADABLE", err.Error())
	}
	if !info.IsDir() {
		return projectInfo{}, projectError("PROJECT_NOT_DIRECTORY", dir+" is not a directory")
	}
	root, err := repository.Root(ctx, dir)
	if err != nil {
		return projectInfo{}, projectError("PROJECT_NOT_REPOSITORY", err.Error())
	}
	if err := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--verify", "--quiet", "HEAD").Run(); err != nil {
		return projectInfo{}, projectError("PROJECT_NO_COMMITS", root+" has no commits yet")
	}
	chosen, err := os.Stat(root)
	if err != nil {
		return projectInfo{}, projectError("PROJECT_UNREADABLE", err.Error())
	}
	argv := repository.DetectCheck(root)
	return projectInfo{
		Root:      root,
		Name:      repository.ProjectID(root),
		Subfolder: !os.SameFile(info, chosen),
		Setup:     repository.DetectSetup(root),
		Check:     projectCheck{Argv: argv, Detected: argv != nil},
	}, nil
}

func projectError(code, message string) *apiError {
	return &apiError{status: http.StatusBadRequest, Code: code, Message: message}
}

// handleProjects registers the first-run routes. chooseFolder shows the native
// folder dialog and returns an empty path when the user cancels it.
func handleProjects(mux *http.ServeMux, chooseFolder func() (string, error)) {
	mux.HandleFunc("POST /project/inspect", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Path string `json:"path"`
		}
		if !decodeJSON(w, r, &req, 8<<10) {
			return
		}
		info, err := inspectProject(r.Context(), strings.TrimSpace(req.Path))
		writeResult(w, info, err)
	})
	mux.HandleFunc("POST /project/choose", func(w http.ResponseWriter, _ *http.Request) {
		var path string
		err := errors.New("no folder dialog")
		if chooseFolder != nil {
			path, err = chooseFolder()
		}
		if err != nil {
			err = &apiError{status: http.StatusInternalServerError, Code: "DIALOG_UNAVAILABLE", Message: err.Error()}
		}
		writeResult(w, map[string]string{"path": path}, err)
	})
}
