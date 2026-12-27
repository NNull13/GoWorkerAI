// Package gh reads GitHub for the GitHub triggers with the logged-in `gh` command
// line, so no credential passes through the daemon.
package gh

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/github"
)

const (
	timeout   = 30 * time.Second
	maxStderr = 200
)

// Read reads a REST path of GitHub. It is a github.API.
func Read(ctx context.Context, path string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", "api", "-H", "Accept: application/vnd.github+json", path)
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "NO_COLOR=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if strings.Contains(stderr.String(), "HTTP 404") {
			return nil, github.ErrNotFound
		}
		if errors.Is(err, exec.ErrNotFound) {
			return nil, errors.New("gh is not installed")
		}
		return nil, fmt.Errorf("gh api failed (run gh auth status): %s", triggers.Trunc(maxStderr, strings.Join(strings.Fields(stderr.String()), " ")))
	}
	return stdout.Bytes(), nil
}
