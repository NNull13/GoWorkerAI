package manifest

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// idPattern restricts project, profile, workflow, step and input IDs.
var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

// Bounds for profiles.*.max_output_bytes: the agent output a step may produce
// before the hub stops it.
const (
	MinOutputBytes = 1 << 10
	MaxOutputBytes = 16 << 20
)

// Validate reports every structural and semantic problem in c as Errors.
// It checks the normalized form of c (see the package documentation), so
// omitted defaults are valid. Instructions files are only checked to be
// local paths; reading them is Load's job. c itself is not modified.
func (c configDTO) Validate(adapters Adapters) error {
	n := c.normalized()
	var errs Errors
	n.validate(&errs, adapters, true)
	return errs.err()
}

// validate collects every violation of a normalized config. publishing adds
// the rules that apply only to a manifest being published, never to a revision
// already stored.
func (c configDTO) validate(errs *Errors, adapters Adapters, publishing bool) {
	c.validateVersion(errs)
	validateDispatchLimit(errs, "max_slots", c.MaxSlots)

	c.validateLanguage(errs)
	c.validateExecutables(errs, adapters)
	if len(c.Projects) == 0 {
		errs.add(CodeRequired, "projects", "at least one project is required")
	}
	checkEntries(errs, "projects", len(c.Projects))
	for _, id := range sortedKeys(c.Projects) {
		path := joinPath("projects", id)
		checkID(errs, path, id)
		c.Projects[id].validate(errs, path)
	}

	c.validateSkills(errs)
	c.validateTools(errs, publishing)
	c.validateProfiles(errs, adapters)
	c.validateTeam(errs, publishing)

	if len(c.Workflows) == 0 {
		errs.add(CodeRequired, "workflows", "at least one workflow is required")
	}
	checkEntries(errs, "workflows", len(c.Workflows))
	for _, id := range sortedKeys(c.Workflows) {
		path := joinPath("workflows", id)
		checkID(errs, path, id)
		c.validateWorkflow(errs, path, c.Workflows[id])
	}
	c.validateTriggers(errs)

	c.validateApprovals(errs)
	c.Rails.validate(errs, "rails")
	c.Retention.validate(errs)
	c.Webhooks.validate(errs)
	if publishing {
		c.validateSendRoutes(errs)
		c.validateSendCycles(errs)
		c.validateRailsCeilings(errs)
		c.validateRailPaths(errs)
		c.validateCheckPrograms(errs)
	}
}

func (c configDTO) validateVersion(errs *Errors) {
	switch c.APIVersion {
	case APIVersion:
	case "":
		errs.add(CodeRequired, "apiVersion", "apiVersion is required")
	default:
		errs.add(CodeUnsupportedVersion, "apiVersion", "unsupported apiVersion %q, want %q", c.APIVersion, APIVersion)
	}
}

func (c configDTO) validateLanguage(errs *Errors) {
	switch c.Language {
	case "", workflows.LanguageEnglish, workflows.LanguageSpanish:
	default:
		errs.add(CodeInvalidValue, "language", "unsupported language %q, want %q or %q", c.Language, workflows.LanguageEnglish, workflows.LanguageSpanish)
	}
}

func (c configDTO) validateExecutables(errs *Errors, adapters Adapters) {
	for _, name := range sortedKeys(c.Executables) {
		path := joinPath("executables", name)
		if x, ok := adapters.lookup(name); !ok || !x.AcceptsExecutable {
			errs.add(CodeUnknownAdapter, path, "adapter %q takes no executable binding", name)
		}
		checkAbsPath(errs, path, c.Executables[name])
	}
}

func (c configDTO) validateApprovals(errs *Errors) {
	switch {
	case c.Approvals.Timeout == "":
	case c.Rails != nil && c.Rails.Approval != nil && c.Rails.Approval.Timeout != "":
		errs.add(CodeConflict, "approvals.timeout", "approvals.timeout is an alias of rails.approval.timeout; set only one")
	default:
		checkDuration(errs, "approvals.timeout", c.Approvals.Timeout, MaxApprovalTimeout)
	}
}

func validateDispatchLimit(errs *Errors, path string, limit *int) {
	if limit != nil && (*limit < 1 || *limit > 64) {
		errs.add(CodeInvalidValue, path, "must be between 1 and 64")
	}
}

func checkID(errs *Errors, path, id string) {
	if !idPattern.MatchString(id) {
		errs.add(CodeInvalidID, path, "ID %q must match %s", id, idPattern)
	}
}

func checkEntries(errs *Errors, path string, n int) {
	if n > MaxEntries {
		errs.add(CodeTooLarge, path, "%d entries declared, more than %d", n, MaxEntries)
	}
}

func checkAbsPath(errs *Errors, path, value string) {
	switch {
	case value == "":
		errs.add(CodeRequired, path, "path is required")
	case strings.ContainsRune(value, 0):
		errs.add(CodeInvalidPath, path, "path must not contain NUL bytes")
	case !filepath.IsAbs(value):
		errs.add(CodeInvalidPath, path, "path %q must be absolute", value)
	}
}

func checkDuration(errs *Errors, path, value string, limit time.Duration) {
	if value == "" {
		errs.add(CodeRequired, path, "duration is required")
		return
	}
	d, err := time.ParseDuration(value)
	if err != nil {
		errs.add(CodeInvalidDuration, path, "invalid duration %q", value)
		return
	}
	if d < MinTimeout || d > limit {
		errs.add(CodeInvalidDuration, path, "duration %s must be between %s and %s", d, MinTimeout, limit)
	}
}

// checkText bounds a string and rejects invalid UTF-8 and NUL bytes. Single
// line values also reject every other control character.
func checkText(errs *Errors, path, s string, limit int, singleLine bool) {
	if len(s) > limit {
		errs.add(CodeTooLarge, path, "%d bytes exceeds the limit of %d", len(s), limit)
		return
	}
	if !utf8.ValidString(s) {
		errs.add(CodeInvalidValue, path, "text must be valid UTF-8")
		return
	}
	forbidden := func(r rune) bool { return r == 0 || (singleLine && unicode.IsControl(r)) }
	if strings.IndexFunc(s, forbidden) >= 0 {
		errs.add(CodeInvalidValue, path, "text contains a forbidden control character")
	}
}

func (c configDTO) validateSendRoutes(errs *Errors) {
	var grants []string
	for _, tool := range c.Tools {
		if tool.Kind == "hub" && tool.Name == workflows.TaskSubmitTool {
			grants = append(grants, tool.Workflows...)
		}
	}
	edges := make(map[string][]string)
	for _, id := range sortedKeys(c.Workflows) {
		flow := c.Workflows[id]
		for _, step := range flow.withBranches("") {
			switch step.Type {
			case StepWorkflow:
				edges[id] = append(edges[id], step.Workflow)
				if slices.Contains(grants, id) {
					errs.add(CodeConflict, joinPath("workflows", id), "workflow %q is in a task.submit grant and cannot send work to workflow %q", id, step.Workflow)
				}
			case StepAgent:
				if slices.ContainsFunc(c.stepCandidates(step.Step), func(candidate stepCandidate) bool {
					return slices.Contains(c.Profiles[candidate.profile].Tools, workflows.TaskSubmitTool)
				}) {
					edges[id] = append(edges[id], grants...)
				}
			}
		}
	}
	longest := make(map[string][]string)
	visiting := make(map[string]int)
	var visit func(string, []string) []string
	visit = func(id string, route []string) []string {
		if at, ok := visiting[id]; ok {
			cycle := append(slices.Clone(route[at:]), id)
			errs.add(CodeConflict, joinPath("workflows", id), "workflow launch cycle: %s", strings.Join(cycle, " -> "))
			return nil
		}
		if known := longest[id]; known != nil {
			return known
		}
		visiting[id] = len(route)
		route = append(route, id)
		var tail []string
		for _, next := range edges[id] {
			if _, ok := c.Workflows[next]; !ok {
				continue
			}
			if candidate := visit(next, route); len(candidate) > len(tail) {
				tail = candidate
			}
		}
		delete(visiting, id)
		longest[id] = append([]string{id}, tail...)
		return longest[id]
	}
	for _, id := range sortedKeys(c.Workflows) {
		if route := visit(id, nil); len(route) > 4 {
			errs.add(CodeConflict, joinPath("workflows", id), "more than 3 levels of workflow launches: %s", strings.Join(route, " -> "))
		}
	}
}
