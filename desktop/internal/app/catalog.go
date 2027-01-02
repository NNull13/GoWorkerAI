package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

type activeCatalog struct {
	Projects map[string]struct {
		Root string `json:"root"`
	} `json:"projects"`
	Profiles map[string]struct {
		Timeout string `json:"timeout"`
	} `json:"profiles"`
	Workflows map[string]workflowForm `json:"workflows"`
}

// resolveStepBudgets copies each agent profile's timeout onto the workflow
// steps that use it, so the browser can compare a step's running time with its budget.
func resolveStepBudgets(cfg *activeCatalog) {
	var resolve func(formSteps)
	resolve = func(steps formSteps) {
		for i := range steps {
			if profile, ok := cfg.Profiles[steps[i].Profile]; ok {
				steps[i].Timeout = profile.Timeout
			}
			for _, branch := range steps[i].Branches {
				resolve(branch.Steps)
			}
		}
	}
	for _, form := range cfg.Workflows {
		resolve(form.Steps)
	}
}

type workflowForm struct {
	Description string                `json:"description,omitempty"`
	Projects    []string              `json:"projects"`
	Inputs      map[string]inputField `json:"inputs"`
	// Steps are in the order of the daemon's step counter: those inside the
	// paths of a decision follow it, path by path.
	Steps formSteps `json:"steps"`
}

type formStep struct {
	ID    string `json:"id"`
	Kind  string `json:"type"`
	Check bool   `json:"check,omitempty"`
	// Profile and Timeout let the cockpit name the agent of a step and its time budget.
	Profile string `json:"profile,omitempty"`
	Timeout string `json:"timeout,omitempty"`
	// Role names the team role of a role step, so the desktop can find the coordinator flow.
	Role string `json:"role,omitempty"`
	// Tool, Action and OnFailure let the story of a task show the turn of a step
	// that uses a tool or carries out an action.
	Tool      string `json:"tool,omitempty"`
	Action    string `json:"action,omitempty"`
	OnFailure string `json:"on_failure,omitempty"`
	// Approval says when an action asks a person: always, the default, by_rule or never.
	Approval string `json:"approval,omitempty"`
	// Workflow is the target of a send step.
	Workflow string `json:"workflow,omitempty"`
	Project  string `json:"project,omitempty"`
	ForEach  string `json:"for_each,omitempty"`
	Wait     *bool  `json:"wait,omitempty"`
	// In is the paths that hold the step, from the outermost one.
	In []formBranch `json:"in,omitempty"`
	// Paths are the ways out of a decision step.
	Paths []formPath `json:"paths,omitempty"`
	// Branches are what a parallel step does at the same time. Each one is a
	// task of its own, so its steps are not in the counter of this workflow.
	Branches []formParallel `json:"branches,omitempty"`
}

type formParallel struct {
	Name  string    `json:"name"`
	Label string    `json:"label,omitempty"`
	Steps formSteps `json:"steps"`
}

type formBranch struct {
	Decision string `json:"decision"`
	Path     string `json:"path"`
}

type formPath struct {
	Name   string `json:"name"`
	Label  string `json:"label,omitempty"`
	Finish bool   `json:"finish,omitempty"`
}

type formSteps []formStep

// elsePath names the last path of every decision, as the daemon does.
const elsePath = "else"

// UnmarshalJSON reads the nested steps of a configuration into one list.
func (s *formSteps) UnmarshalJSON(data []byte) error {
	var nested []nestedStep
	if err := json.Unmarshal(data, &nested); err != nil {
		return err
	}
	*s = flatSteps(nil, nested, nil)
	return nil
}

type nestedStep struct {
	formStep
	Paths []nestedPath `json:"paths"`
	Else  nestedPath   `json:"else"`
}

type nestedPath struct {
	Name  string       `json:"name"`
	Label string       `json:"label"`
	Steps []nestedStep `json:"steps"`
	Then  string       `json:"then"`
}

func flatSteps(flat formSteps, steps []nestedStep, in []formBranch) formSteps {
	for _, nested := range steps {
		step, at := nested.formStep, len(flat)
		step.In = in
		flat = append(flat, step)
		if step.Kind != "decision" {
			continue
		}
		nested.Else.Name = elsePath
		for _, path := range append(nested.Paths, nested.Else) {
			flat[at].Paths = append(flat[at].Paths, formPath{Name: path.Name, Label: path.Label, Finish: path.Then == "finish"})
			flat = flatSteps(flat, path.Steps, append(slices.Clip(in), formBranch{Decision: step.ID, Path: path.Name}))
		}
	}
	return flat
}

type inputField struct {
	Type        string   `json:"type"`
	Required    bool     `json:"required"`
	MaxBytes    int      `json:"max_bytes,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Description string   `json:"description,omitempty"`
}

func (b *ClientBackend) config(ctx context.Context) (activeCatalog, error) {
	return b.configForRevision(ctx, "")
}

func (b *ClientBackend) configForRevision(ctx context.Context, expectedID string) (activeCatalog, error) {
	if expectedID != "" {
		b.catalogMu.Lock()
		if b.cachedRev == expectedID {
			cached := b.cachedForm
			b.catalogMu.Unlock()
			return cached, nil
		}
		b.catalogMu.Unlock()
	}
	revision, err := b.api.GetConfig(ctx)
	if errors.Is(err, &client.APIError{StatusCode: http.StatusNotFound}) ||
		errors.Is(err, &client.APIError{Code: "NO_ACTIVE_CONFIG"}) {
		return activeCatalog{}, nil
	}
	if err != nil {
		return activeCatalog{}, b.mapError(err)
	}
	if revision.ID != "" {
		b.catalogMu.Lock()
		if b.cachedRev == revision.ID {
			cached := b.cachedForm
			b.catalogMu.Unlock()
			return cached, nil
		}
		b.catalogMu.Unlock()
	}
	var cfg activeCatalog
	if err := json.Unmarshal(revision.Data, &cfg); err != nil {
		return activeCatalog{}, &apiError{status: http.StatusInternalServerError, Code: "CONFIG_INVALID", Message: "could not read the active workflow catalog"}
	}
	resolveStepBudgets(&cfg)
	if revision.ID != "" {
		b.catalogMu.Lock()
		b.cachedRev = revision.ID
		b.cachedForm = cfg
		b.catalogMu.Unlock()
	}
	return cfg, nil
}

// The socket includes validation paths in the message, including one line per
// field when several fail. Keep the complete message alongside the first path.
var (
	inputPath  = regexp.MustCompile(`INPUT_INVALID at (inputs(?:\.[A-Za-z0-9_.-]+)?):`)
	configPath = regexp.MustCompile(`(?m)^\s*[A-Z_]+ at (\S+): `)
)

func validationPath(err *client.APIError) string {
	path := map[string]*regexp.Regexp{"INPUT_INVALID": inputPath, "CONFIG_INVALID": configPath}[err.Code]
	if path == nil {
		return ""
	}
	if match := path.FindStringSubmatch(err.Message); match != nil {
		return match[1]
	}
	return ""
}

func (b *ClientBackend) CheckoutCommand(ctx context.Context, id string) (string, error) {
	task, err := b.api.GetTask(ctx, id)
	if err != nil {
		return "", b.mapError(err)
	}
	if task.Delivery == nil || task.Delivery.Branch == "" {
		return "", &apiError{status: http.StatusConflict, Code: "CONFLICT", Message: "this task has no delivered branch"}
	}
	cfg, err := b.config(ctx)
	if err != nil {
		return "", err
	}
	return checkoutCommand(cfg.Projects[task.Project].Root, task.Delivery.Branch), nil
}

func checkoutCommand(root, branch string) string {
	if root != "" {
		return "git -C " + shellQuote(root) + " switch " + shellQuote(branch)
	}
	return "git switch " + shellQuote(branch)
}

func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@%+=:,./-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
