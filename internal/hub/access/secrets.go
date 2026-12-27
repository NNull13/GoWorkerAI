package access

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const (
	// MaxSecret bounds the value of a secret.
	MaxSecret = 8 << 10
	// ToolTrialTimeout leaves time for a server that is downloaded the first time.
	ToolTrialTimeout = 90 * time.Second
)

var secretName = regexp.MustCompile(`^[a-z0-9_-][a-z0-9_.-]{0,63}$`)

// ToolProbe connects a tool and lists what it offers.
type ToolProbe func(context.Context, workflows.Tool, process.Secrets) ([]tools.Info, error)

// ToolTrial is what a tool offers, and the path of its program if it has one.
type ToolTrial struct {
	Command string
	Tools   []tools.Info
}

// Secret returns a secret that the hub keeps for the tools of the agents.
func (h *Access) Secret(name string) (string, error) {
	if !secretName.MatchString(name) || h.Files.Root == "" {
		return "", fmt.Errorf("secret %s is not valid", name)
	}
	data, err := os.ReadFile(filepath.Join(h.Files.Secrets(), name))
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("secret %s has no value yet: give it in the window, or with goworker secrets set", name)
	}
	return string(data), err
}

// SetSecret keeps a secret in a file that only the user of the daemon can read.
// Nothing returns or logs it, and it goes away with the last tool that names it.
func (h *Access) SetSecret(_ context.Context, name, value string) error {
	value = strings.TrimSpace(value)
	if !secretName.MatchString(name) {
		return &fault.Error{Kind: fault.InputInvalid, Err: errors.New("the name of a secret has lowercase letters, digits, _, . or -")}
	}
	if value == "" || len(value) > MaxSecret || strings.ContainsAny(value, "\r\n\x00") {
		return &fault.Error{Kind: fault.InputInvalid, Err: fmt.Errorf("a secret must be one line of 1 to %d bytes", MaxSecret)}
	}
	h.PolicyLock.Lock()
	defer h.PolicyLock.Unlock()
	if err := os.MkdirAll(h.Files.Secrets(), 0o700); err != nil {
		return err
	}
	return statedir.WriteFile(filepath.Join(h.Files.Secrets(), name), []byte(value))
}

// SecretNames lists the secrets that have a value.
func (h *Access) SecretNames() ([]string, error) {
	entries, err := os.ReadDir(h.Files.Secrets())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	names := []string{}
	for _, entry := range entries {
		if secretName.MatchString(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

// PruneSecrets deletes the secrets that no tool names anymore, except keep.
func (h *Access) PruneSecrets(cat workflows.Catalog, keep ...string) {
	if h.Files.Root == "" {
		return
	}
	used := make(map[string]bool)
	for _, name := range keep {
		used["secret:"+name] = true
	}
	for _, tool := range cat.Tools {
		used[tool.Credential] = true
		for _, ref := range tool.Env {
			used[ref] = true
		}
	}
	names, err := h.SecretNames()
	if err != nil {
		log.Printf("list the secrets: %v", err)
	}
	for _, name := range names {
		if used["secret:"+name] {
			continue
		}
		if err := os.Remove(filepath.Join(h.Files.Secrets(), name)); err != nil {
			log.Printf("delete an unused secret: %v", err)
		}
	}
}

// TryTool connects a tool that need not be published: an MCP server lists what it
// offers, and a mail tool signs in. It keeps nothing. The secrets of the request
// go before the ones that the hub keeps.
func (h *Access) TryTool(ctx context.Context, definition json.RawMessage, secrets map[string]string) (ToolTrial, error) {
	if h.ProbeTool == nil {
		return ToolTrial{}, errors.New("this daemon cannot try tools")
	}
	def, err := manifest.ParseTool(definition, exec.LookPath)
	if err != nil {
		return ToolTrial{}, &fault.Error{Kind: fault.InputInvalid, Err: err}
	}
	ctx, cancel := context.WithTimeout(ctx, ToolTrialTimeout)
	defer cancel()
	infos, err := h.ProbeTool(ctx, def, func(name string) (string, error) {
		if value := strings.TrimSpace(secrets[name]); value != "" {
			return value, nil
		}
		return h.Secret(name)
	})
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = errors.New("the tool did not answer in time")
		}
		return ToolTrial{}, &fault.Error{Kind: fault.InputInvalid, Err: err}
	}
	return ToolTrial{Command: def.Command, Tools: infos}, nil
}
