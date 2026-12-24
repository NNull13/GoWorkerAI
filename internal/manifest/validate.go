package manifest

import (
	"encoding/base64"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/internal/skills"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// idPattern restricts project, profile, workflow, step and input IDs.
var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

// Validate reports every structural and semantic problem in c as Errors.
// It checks the normalized form of c (see the package documentation), so
// omitted defaults are valid. Instructions files are only checked to be
// local paths; reading them is Load's job. c itself is not modified.
// Bounds for profiles.*.max_output_bytes: the agent output a step may produce
// before the hub stops it.
const (
	MinOutputBytes = 1 << 10
	MaxOutputBytes = 16 << 20
)

func (c configDTO) Validate(adapters Adapters) error {
	n := c.normalized()
	var errs Errors
	n.validate(&errs, adapters, true)
	return errs.err()
}

// validate checks a normalized config.
// validate collects every violation. publishing adds the rules that apply only
// to a manifest being published, never to a revision already stored.
func (c configDTO) validate(errs *Errors, adapters Adapters, publishing bool) {
	switch c.APIVersion {
	case APIVersion:
	case "":
		errs.add(CodeRequired, "apiVersion", "apiVersion is required")
	default:
		errs.add(CodeUnsupportedVersion, "apiVersion", "unsupported apiVersion %q, want %q", c.APIVersion, APIVersion)
	}

	validateDispatchLimit(errs, "max_slots", c.MaxSlots)

	switch c.Language {
	case "", workflows.LanguageEnglish, workflows.LanguageSpanish:
	default:
		errs.add(CodeInvalidValue, "language", "unsupported language %q, want %q or %q", c.Language, workflows.LanguageEnglish, workflows.LanguageSpanish)
	}

	for _, name := range sortedKeys(c.Executables) {
		path := joinPath("executables", name)
		if x, ok := adapters.lookup(name); !ok || !x.AcceptsExecutable {
			errs.add(CodeUnknownAdapter, path, "adapter %q takes no executable binding", name)
		}
		checkAbsPath(errs, path, c.Executables[name])
	}

	if len(c.Projects) == 0 {
		errs.add(CodeRequired, "projects", "at least one project is required")
	}
	checkEntries(errs, "projects", len(c.Projects))
	for _, id := range sortedKeys(c.Projects) {
		path := joinPath("projects", id)
		checkID(errs, path, id)
		c.Projects[id].validate(errs, path)
	}

	checkEntries(errs, "skills", len(c.Skills))
	for _, id := range sortedKeys(c.Skills) {
		item := c.Skills[id]
		path := joinPath("skills", id)
		if !regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`).MatchString(id) {
			errs.add(CodeInvalidID, path, "invalid skill name %q", id)
		}
		if item.Path != "" {
			if !filepath.IsLocal(item.Path) || strings.Contains("/"+filepath.ToSlash(item.Path)+"/", "/../") {
				errs.add(CodeInvalidPath, path+".path", "skill path must be local and contain no ..")
			}
			if len(item.Files) > 0 || item.Description != "" {
				errs.add(CodeConflict, path, "skill path and snapshot files are mutually exclusive")
			}
		} else {
			value := skills.Skill{Name: id, Description: item.Description}
			for _, f := range item.Files {
				data, err := base64.StdEncoding.DecodeString(f.Data)
				if err != nil {
					errs.add(CodeInvalidValue, path, "invalid file data")
					continue
				}
				value.Files = append(value.Files, skills.File{Path: f.Path, Data: data})
			}
			if err := skills.Validate(value); err != nil {
				errs.add(CodeInvalidValue, path, "%v", err)
			}
		}
	}
	c.validateTools(errs, publishing)
	checkEntries(errs, "profiles", len(c.Profiles))
	for _, id := range sortedKeys(c.Profiles) {
		path := joinPath("profiles", id)
		checkID(errs, path, id)
		c.Profiles[id].validate(errs, path, adapters)
		if c.Profiles[id].Adapter == "codex" {
			for _, server := range c.Tools {
				if server.Kind != "mcp" || server.Mode != "direct" || len(server.Env) == 0 {
					continue
				}
				for _, grant := range c.Profiles[id].Tools {
					if grant == server.Name || grant == server.Name+".*" || (strings.HasPrefix(grant, server.Name+".") && slices.Contains(server.Expose, strings.TrimPrefix(grant, server.Name+"."))) {
						errs.add(CodeUnsupported, joinPath(path, "tools"), "direct MCP server %s declares env, which Codex does not support", server.Name)
						break
					}
				}
			}
		}
		seenSkills := map[string]bool{}
		for i, name := range c.Profiles[id].Skills {
			skillPath := indexPath(joinPath(path, "skills"), i)
			if _, ok := c.Skills[name]; !ok {
				errs.add(CodeInvalidValue, skillPath, "unknown skill %q", name)
			} else if seenSkills[name] {
				errs.add(CodeInvalidValue, skillPath, "skill %q is listed more than once", name)
			}
			seenSkills[name] = true
		}
		for i, grant := range c.Profiles[id].Tools {
			if !c.hasGrant(grant) {
				errs.add(CodeInvalidValue, indexPath(joinPath(path, "tools"), i), "unknown tool grant %q", grant)
			}
		}
	}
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

	if c.Approvals.Timeout != "" {
		if c.Rails != nil && c.Rails.Approval != nil && c.Rails.Approval.Timeout != "" {
			errs.add(CodeConflict, "approvals.timeout", "approvals.timeout is an alias of rails.approval.timeout; set only one")
		} else {
			checkDuration(errs, "approvals.timeout", c.Approvals.Timeout, MaxApprovalTimeout)
		}
	}
	c.Rails.validate(errs, "rails")
	c.Retention.validate(errs)
	c.Webhooks.validate(errs)
	if publishing {
		c.validateRailsCeilings(errs)
		c.validateRailPaths(errs)
		c.validateCheckPrograms(errs)
	}
}

// validateCheckPrograms rejects a relative path as the program of a check or
// its lint, which would not run from the task workspace.
func (c configDTO) validateCheckPrograms(errs *Errors) {
	for _, id := range sortedKeys(c.Projects) {
		check, path := c.Projects[id].Check, joinPath(joinPath("projects", id), "check")
		checkProgram(errs, joinPath(path, "argv"), check.Argv)
		if check.Lint != nil {
			checkProgram(errs, joinPath(joinPath(path, "lint"), "argv"), check.Lint.Argv)
		}
	}
}

func checkProgram(errs *Errors, argvPath string, argv []string) {
	if len(argv) > 0 && strings.Contains(argv[0], "/") && !filepath.IsAbs(argv[0]) {
		errs.add(CodeInvalidPath, indexPath(argvPath, 0), "program %q must be an absolute path or a name on PATH; for a script of the project, use its interpreter, such as [\"sh\", %q]", argv[0], argv[0])
	}
}

func validateDispatchLimit(errs *Errors, path string, limit *int) {
	if limit != nil && (*limit < 1 || *limit > 64) {
		errs.add(CodeInvalidValue, path, "must be between 1 and 64")
	}
}

func (p Project) validate(errs *Errors, path string) {
	validateDispatchLimit(errs, joinPath(path, "max_parallel"), p.MaxParallel)
	rootPath := joinPath(path, "root")
	checkAbsPath(errs, rootPath, p.Root)
	if filepath.IsAbs(p.Root) && filepath.Dir(p.Root) == p.Root {
		errs.add(CodeInvalidPath, rootPath, "project root must not be the file system root")
	}
	if p.BaseBranch != "" && !validBranch(p.BaseBranch) {
		errs.add(CodeInvalidValue, joinPath(path, "base_branch"), "invalid branch name %q", p.BaseBranch)
	}
	p.Check.validate(errs, joinPath(path, "check"))
	p.Check.validateLint(errs, joinPath(path, "check"))
	p.validateCheckParallel(errs, joinPath(path, "check"))
	p.Rails.validate(errs, joinPath(path, "rails"))
}

func (cmd Command) validate(errs *Errors, path string) {
	timeoutPath := joinPath(path, "timeout")
	formatPath := joinPath(path, "format")
	if cmd.Format != "" && cmd.Format != workflows.CheckFormatGoTest {
		errs.add(CodeInvalidValue, formatPath, "format must be go_test")
	} else if cmd.Format != "" && len(cmd.Argv) == 0 {
		errs.add(CodeInvalidValue, formatPath, "format requires argv")
	}
	if len(cmd.Argv) == 0 {
		if cmd.Timeout != "" {
			errs.add(CodeInvalidValue, timeoutPath, "timeout requires argv")
		}
		return
	}
	argvPath := joinPath(path, "argv")
	if len(cmd.Argv) > MaxArgs {
		errs.add(CodeTooLarge, argvPath, "argv has %d entries, more than %d", len(cmd.Argv), MaxArgs)
	}
	for i, arg := range cmd.Argv {
		if arg == "" {
			errs.add(CodeInvalidValue, indexPath(argvPath, i), "argument must not be empty")
			continue
		}
		checkText(errs, indexPath(argvPath, i), arg, MaxArgBytes, false)
	}
	checkDuration(errs, timeoutPath, cmd.Timeout, MaxRunTimeout)
}

// validateLint checks the lint command of a project check. Lint has no format
// and cannot nest another lint.
func (cmd Command) validateLint(errs *Errors, path string) {
	if cmd.Lint == nil {
		return
	}
	lintPath := joinPath(path, "lint")
	switch {
	case len(cmd.Argv) == 0:
		errs.add(CodeInvalidValue, lintPath, "lint requires check argv")
	case len(cmd.Lint.Argv) == 0:
		errs.add(CodeInvalidValue, joinPath(lintPath, "argv"), "lint requires argv")
	case cmd.Lint.Format != "" || cmd.Lint.Lint != nil || cmd.Lint.MaxParallel != nil:
		errs.add(CodeInvalidValue, lintPath, "lint accepts only argv and timeout")
	}
	cmd.Lint.validate(errs, lintPath)
}

// validateCheckParallel checks check.max_parallel: it needs a check command
// and cannot exceed the project's own max_parallel (default 1).
func (p Project) validateCheckParallel(errs *Errors, path string) {
	limit := p.Check.MaxParallel
	if limit == nil {
		return
	}
	limitPath := joinPath(path, "max_parallel")
	ceiling := dispatchLimit(p.MaxParallel)
	switch {
	case len(p.Check.Argv) == 0:
		errs.add(CodeInvalidValue, limitPath, "max_parallel requires argv")
	case *limit < 1 || *limit > ceiling:
		errs.add(CodeInvalidValue, limitPath, "must be between 1 and the project max_parallel (%d)", ceiling)
	}
}

func (p Profile) validate(errs *Errors, path string, adapters Adapters) {
	adapterPath := joinPath(path, "adapter")
	adapter, knownAdapter := adapters.lookup(p.Adapter)
	switch {
	case p.Adapter == "":
		errs.add(CodeRequired, adapterPath, "adapter is required")
	case !knownAdapter:
		if len(adapters) == 0 {
			errs.add(CodeUnknownAdapter, adapterPath, "unknown adapter %q: no adapters are configured", p.Adapter)
			break
		}
		errs.add(CodeUnknownAdapter, adapterPath, "unknown adapter %q, want one of %s", p.Adapter, adapters.names())
	}
	p.validateModels(errs, path, adapter)

	if p.Instructions != "" && p.InstructionsFile != "" {
		errs.add(CodeConflict, path, "instructions and instructions_file are mutually exclusive")
	}
	checkText(errs, joinPath(path, "instructions"), p.Instructions, MaxInstructionsBytes, false)
	if p.InstructionsFile != "" && !filepath.IsLocal(p.InstructionsFile) {
		errs.add(CodeInvalidPath, joinPath(path, "instructions_file"),
			"instructions_file %q must be a relative path inside the manifest directory", p.InstructionsFile)
	}

	checkDuration(errs, joinPath(path, "timeout"), p.Timeout, MaxRunTimeout)
	if p.MaxContinues != nil {
		if *p.MaxContinues < 0 || *p.MaxContinues > 4 {
			errs.add(CodeInvalidValue, joinPath(path, "max_continues"), "must be between 0 and 4")
		} else if *p.MaxContinues > 0 && knownAdapter && !adapter.StepContinuation {
			errs.add(CodeUnsupported, joinPath(path, "max_continues"), "adapter %q cannot continue steps", p.Adapter)
		}
	}
	if p.MaxTurns != nil {
		if *p.MaxTurns < 1 || *p.MaxTurns > 500 {
			errs.add(CodeInvalidValue, joinPath(path, "max_turns"), "must be between 1 and 500")
		} else if knownAdapter && !adapter.MaxTurns {
			errs.add(CodeUnsupported, joinPath(path, "max_turns"), "adapter %q cannot enforce a turn limit", p.Adapter)
		}
	}
	if p.MaxOutputBytes != nil && (*p.MaxOutputBytes < MinOutputBytes || *p.MaxOutputBytes > MaxOutputBytes) {
		errs.add(CodeInvalidValue, joinPath(path, "max_output_bytes"), "must be between %d and %d", MinOutputBytes, MaxOutputBytes)
	}

	if p.Isolation != IsolationNone {
		errs.add(CodeUnsupported, joinPath(path, "isolation"),
			"isolation %q is not supported; only %q is available", p.Isolation, IsolationNone)
	}

	nativePath := joinPath(path, "native")
	if p.Native.Shell != "" {
		errs.add(CodeUnsupported, joinPath(nativePath, "shell"),
			"native.shell was replaced by access (read_only, edit or edit_and_run) and network; remove native.shell")
	}
	accessPath := joinPath(path, "access")
	switch p.Access {
	case AccessReadOnly, AccessEdit, AccessEditAndRun:
		policy := workflows.Policy{Access: p.Access, Network: p.Network}
		switch {
		case !knownAdapter || adapter.allows(policy):
		case adapter.allowsAccess(p.Access):
			errs.add(CodeUnsupported, joinPath(path, "network"),
				"adapter %q cannot enforce access %q with network %t; it supports: %s",
				p.Adapter, p.Access, p.Network, adapter.policyList())
		default:
			errs.add(CodeUnsupported, accessPath,
				"adapter %q cannot enforce access %q; it supports: %s", p.Adapter, p.Access, adapter.policyList())
		}
	default:
		errs.add(CodeInvalidValue, accessPath, "unknown access %q, want %q, %q or %q",
			p.Access, AccessReadOnly, AccessEdit, AccessEditAndRun)
	}
	if len(p.Native.MCP) > 0 {
		errs.add(CodeUnsupported, joinPath(nativePath, "mcp"), "native MCP servers are not supported yet")
	}
}

func (c configDTO) validateWorkflow(errs *Errors, path string, w Workflow) {
	projectsPath := joinPath(path, "projects")
	if len(w.Projects) == 0 {
		errs.add(CodeRequired, projectsPath, "at least one project is required")
	}
	seen := make(map[string]bool, len(w.Projects))
	for i, id := range w.Projects {
		_, known := c.Projects[id]
		switch {
		case seen[id]:
			errs.add(CodeInvalidValue, indexPath(projectsPath, i), "project %q is listed more than once", id)
		case !known:
			errs.add(CodeUnknownProject, indexPath(projectsPath, i), "unknown project %q", id)
		}
		seen[id] = true
	}

	w.Rails.validate(errs, joinPath(path, "rails"))

	inputsPath := joinPath(path, "inputs")
	if len(w.Inputs) > MaxInputs {
		errs.add(CodeTooLarge, inputsPath, "%d inputs declared, more than %d", len(w.Inputs), MaxInputs)
	}
	for _, name := range sortedKeys(w.Inputs) {
		inputPath := joinPath(inputsPath, name)
		checkID(errs, inputPath, name)
		w.Inputs[name].validate(errs, inputPath)
	}

	stepsPath := joinPath(path, "steps")
	flat := w.flat(path)
	switch {
	case len(flat) == 0:
		errs.add(CodeRequired, stepsPath, "at least one step is required")
	case len(flat) > MaxSteps:
		errs.add(CodeTooLarge, stepsPath, "%d steps declared, more than %d", len(flat), MaxSteps)
	}
	order := waysOf(w.domain("", nil))
	// first maps each step ID to the position where it is first declared. From
	// here on the steps are in one list.
	first := make(map[string]int, len(flat))
	w.Steps = make([]Step, len(flat))
	for i, s := range flat {
		w.Steps[i] = s.Step
		if _, ok := first[s.ID]; !ok && s.ID != "" {
			first[s.ID] = i
		}
	}
	for i, s := range flat {
		c.validateStep(errs, w, i, s, first, order)
	}
	if order.flow.Decides() {
		c.validateWays(errs, flat, order)
	}
}

func (c configDTO) validateStep(errs *Errors, w Workflow, pos int, at flatStep, first map[string]int, order ways) {
	path, s, nextIsCheck := at.path, at.Step, at.beforeCheck
	idPath := joinPath(path, "id")
	switch {
	case s.ID == "":
		errs.add(CodeRequired, idPath, "step id is required")
	case first[s.ID] != pos:
		errs.add(CodeDuplicateStep, idPath, "step id %q is already used by step %d", s.ID, first[s.ID])
	default:
		checkID(errs, idPath, s.ID)
	}

	if s.FreshSession != nil && s.Type != StepAgent {
		errs.add(CodeInvalidValue, joinPath(path, "fresh_session"), "fresh_session is only valid on an agent step")
	}
	if s.AllowEmpty != nil && s.Type != StepAgent {
		errs.add(CodeInvalidValue, joinPath(path, "allow_empty"), "allow_empty is only valid on an agent step")
	}
	if s.Type != StepAgent {
		forbid(errs, path, "check", s.Type, s.Check != nil)
		forbid(errs, path, "role", s.Type, s.Role != "")
		forbid(errs, path, "cross_provider", s.Type, s.CrossProvider != nil)
	}

	if s.Type != StepDecision {
		forbid(errs, path, "paths", s.Type, len(s.Paths) > 0)
		forbid(errs, path, "else", s.Type, s.Else != nil)
		forbid(errs, path, "unknown", s.Type, s.Unknown != "")
	}

	if s.MaxFixAttempts != nil {
		fixPath := joinPath(path, "max_fix_attempts")
		if *s.MaxFixAttempts < 1 || *s.MaxFixAttempts > 5 {
			errs.add(CodeInvalidValue, fixPath, "max_fix_attempts must be from 1 to 5")
		}
		if s.Type != StepAgent || (!nextIsCheck && !s.hasImplicitCheck()) {
			errs.add(CodeInvalidValue, fixPath, "max_fix_attempts is only valid on an agent step immediately followed by a check step or with check: true")
		}
	}
	if s.hasImplicitCheck() {
		checkPath := joinPath(path, "check")
		id := s.ID + implicitCheckSuffix
		checkID(errs, checkPath, id)
		if _, used := first[id]; used {
			errs.add(CodeDuplicateStep, checkPath, "implicit check step ID %q is already used", id)
		}
		if nextIsCheck {
			errs.add(CodeConflict, checkPath, "an implicit check cannot be followed by an explicit check")
		}
		c.validateCheckProjects(errs, checkPath, w)
		c.validateEditAccess(errs, checkPath, s)
	}

	if s.MaxRevisions != nil {
		revisionsPath := joinPath(path, "max_revisions")
		if *s.MaxRevisions < 1 || *s.MaxRevisions > 5 {
			errs.add(CodeInvalidValue, revisionsPath, "max_revisions must be from 1 to 5")
		}
		if s.Type != StepApproval {
			errs.add(CodeInvalidValue, revisionsPath, "max_revisions is only valid on an approval step")
		}
	}

	if s.Revise != "" {
		c.validateRevise(errs, joinPath(path, "revise"), w, pos, s, first, order)
	}
	if s.Policy != "" {
		policyPath := joinPath(path, "policy")
		switch {
		case s.Type != StepApproval:
			errs.add(CodeInvalidValue, policyPath, "policy is only valid on an approval step")
		case s.Policy != workflows.ApprovalAlways && s.Policy != workflows.ApprovalByRisk && s.Policy != workflows.ApprovalNever:
			errs.add(CodeInvalidValue, policyPath, "unknown policy %q, want %q, %q or %q",
				s.Policy, workflows.ApprovalAlways, workflows.ApprovalByRisk, workflows.ApprovalNever)
		}
	}
	if s.Judge != "" {
		validateJudge(errs, joinPath(path, "judge"), w, pos, s, first, order)
	}

	if s.Context != nil {
		contextPath := joinPath(path, "context")
		if s.Type != StepAgent {
			errs.add(CodeInvalidValue, contextPath, "context is only valid on an agent step")
		} else {
			s.Context.validate(errs, contextPath, w.Inputs)
		}
	}

	if s.Wake != nil {
		validateWake(errs, joinPath(path, "wake"), s)
	}

	if s.Rework != nil {
		c.validateRework(errs, joinPath(path, "rework"), w, pos, s, first, order)
	}

	if s.Output != nil {
		outputPath := joinPath(path, "output")
		if s.Type != StepAgent {
			errs.add(CodeInvalidValue, outputPath, "output is only valid on an agent step")
		} else {
			s.Output.validate(errs, outputPath)
		}
	}

	switch s.Type {
	case StepAgent:
		candidates := c.stepCandidates(s)
		if slices.ContainsFunc(candidates, func(candidate stepCandidate) bool {
			p := c.Profiles[candidate.profile]
			return p.MaxContinues != nil && *p.MaxContinues > 0
		}) {
			if w.FreshSession || (s.FreshSession != nil && *s.FreshSession) {
				errs.add(CodeInvalidValue, joinPath(path, "fresh_session"), "continuation requires a persistent session")
			}
			if s.Output == nil || !slices.ContainsFunc(s.Output.Fields, isContinuationStatus) {
				errs.add(CodeInvalidValue, joinPath(path, "output.fields"), "continuation requires status to be a required string with max_bytes 10 and enum [done, incomplete]")
			}
		}
		profilePath := joinPath(path, "profile")
		rolePath := joinPath(path, "role")
		switch {
		case s.Profile == "" && s.Role == "":
			errs.add(CodeRequired, profilePath, "agent steps need exactly one of profile or role")
		case s.Profile != "" && s.Role != "":
			errs.add(CodeConflict, rolePath, "profile and role are mutually exclusive")
		case s.Role != "" && len(candidates) == 0:
			errs.add(CodeInvalidValue, rolePath, "unknown team role %q", s.Role)
		case s.Profile != "" && !hasKey(c.Profiles, s.Profile):
			errs.add(CodeUnknownProfile, profilePath, "unknown profile %q", s.Profile)
		}
		if s.CrossProvider != nil && *s.CrossProvider {
			c.validateCrossProvider(errs, joinPath(path, "cross_provider"), w.Steps[:pos], s, candidates, order)
		}
		checkText(errs, joinPath(path, "prompt"), s.Prompt, MaxPromptBytes, false)
		checkRefs(errs, joinPath(path, "from"), w, s.From, pos, first, order)
		forbid(errs, path, "of", s.Type, len(s.Of) > 0)
	case StepCheck:
		forbid(errs, path, "profile", s.Type, s.Profile != "")
		forbid(errs, path, "prompt", s.Type, s.Prompt != "")
		forbid(errs, path, "from", s.Type, len(s.From) > 0)
		forbid(errs, path, "of", s.Type, len(s.Of) > 0)
		c.validateCheckProjects(errs, path, w)
	case StepApproval:
		forbid(errs, path, "profile", s.Type, s.Profile != "")
		forbid(errs, path, "prompt", s.Type, s.Prompt != "")
		forbid(errs, path, "from", s.Type, len(s.From) > 0)
		ofPath := joinPath(path, "of")
		if len(s.Of) == 0 {
			errs.add(CodeRequired, ofPath, "approval steps must name the steps they review")
		}
		checkRefs(errs, ofPath, w, s.Of, pos, first, order)
		if len(s.Of) > 0 && !slices.ContainsFunc(s.Of, func(id string) bool { return order.sure(id, s.ID) }) {
			errs.add(CodeInvalidValue, ofPath, "name at least one step that always runs before this approval")
		}
	case StepDecision:
		forbid(errs, path, "profile", s.Type, s.Profile != "")
		forbid(errs, path, "prompt", s.Type, s.Prompt != "")
		forbid(errs, path, "from", s.Type, len(s.From) > 0)
		forbid(errs, path, "of", s.Type, len(s.Of) > 0)
		validateDecision(errs, w, at, first, order)
	case "":
		errs.add(CodeRequired, joinPath(path, "type"), "step type is required")
	default:
		errs.add(CodeInvalidValue, joinPath(path, "type"), "unknown step type %q, want %q, %q, %q or %q",
			s.Type, StepAgent, StepCheck, StepApproval, StepDecision)
	}
}

func (c configDTO) validateCheckProjects(errs *Errors, path string, w Workflow) {
	for _, id := range w.Projects {
		if p, ok := c.Projects[id]; ok && len(p.Check.Argv) == 0 {
			errs.add(CodeRequired, path, "project %q has no check command", id)
		}
	}
}

func (c configDTO) validateCrossProvider(errs *Errors, path string, earlier []Step, s Step, reviewers []stepCandidate, order ways) {
	if s.Role == "" {
		errs.add(CodeInvalidValue, path, "cross_provider requires a role")
		return
	}
	if len(reviewers) == 0 {
		return // The unknown role is reported at the role field.
	}
	found := false
	for i := len(earlier) - 1; i >= 0; i-- {
		// Paths can bring several editors here, up to one that always runs.
		if earlier[i].Type != StepAgent || !order.can(earlier[i].ID, s.ID) {
			continue
		}
		editors := c.stepCandidates(earlier[i])
		if !slices.ContainsFunc(editors, func(editor stepCandidate) bool {
			return canEdit(c.Profiles[editor.profile].Access)
		}) {
			continue
		}
		for _, editor := range editors {
			profile, ok := c.Profiles[editor.profile]
			if !ok || slices.ContainsFunc(reviewers, func(reviewer stepCandidate) bool {
				p, known := c.Profiles[reviewer.profile]
				return known && p.Adapter != profile.Adapter
			}) {
				continue
			}
			if editor.member == "" {
				errs.add(CodeInvalidValue, path, "no cross-provider reviewer for profile %q", editor.profile)
			} else {
				errs.add(CodeInvalidValue, path, "no cross-provider reviewer for member %q", editor.member)
			}
		}
		if order.sure(earlier[i].ID, s.ID) {
			return
		}
		found = true
	}
	if !found {
		errs.add(CodeInvalidValue, path, "cross_provider requires an earlier edit-capable agent step")
	}
}

// validateJudge checks that judge names an earlier agent step whose output
// declares a string verdict, and that its optional needs_human and
// risk_reasons fields have the types the gate reads.
func validateJudge(errs *Errors, path string, w Workflow, pos int, s Step, first map[string]int, order ways) {
	if s.Type != StepApproval {
		errs.add(CodeInvalidValue, path, "judge is only valid on an approval step")
		return
	}
	i, ok := first[s.Judge]
	switch {
	case !ok:
		errs.add(CodeUnknownStep, path, "unknown step %q", s.Judge)
		return
	case i >= pos:
		errs.add(CodeForwardRef, path, "step %q is not declared before this step", s.Judge)
		return
	case w.Steps[i].Type != StepAgent || w.Steps[i].Output == nil:
		errs.add(CodeInvalidValue, path, "judge must name an agent step with an output")
		return
	case !order.can(s.Judge, s.ID):
		errs.add(CodeInvalidValue, path, "step %q never runs in a task that reaches this step", s.Judge)
		return
	}
	want := map[string]string{workflows.FieldVerdict: InputString, workflows.FieldNeedsHuman: InputBoolean, workflows.FieldRiskReasons: InputString}
	verdict := false
	for _, f := range w.Steps[i].Output.Fields {
		kind, ok := want[f.Name]
		if !ok {
			continue
		}
		if f.Type != kind {
			errs.add(CodeInvalidValue, path, "judge step %q output field %q must be a %s", s.Judge, f.Name, kind)
		}
		verdict = verdict || f.Name == workflows.FieldVerdict
	}
	if !verdict {
		errs.add(CodeInvalidValue, path, "judge step %q output must declare a %q string field", s.Judge, workflows.FieldVerdict)
	}
}

// validateRevise checks that revise names an earlier agent step that may edit.
func (c configDTO) validateRevise(errs *Errors, path string, w Workflow, pos int, s Step, first map[string]int, order ways) {
	if s.Type != StepApproval {
		errs.add(CodeInvalidValue, path, "revise is only valid on an approval step")
		return
	}
	i, ok := first[s.Revise]
	switch {
	case !ok:
		errs.add(CodeUnknownStep, path, "unknown step %q", s.Revise)
	case i >= pos:
		errs.add(CodeForwardRef, path, "step %q is not declared before this step", s.Revise)
	case w.Steps[i].Type != StepAgent:
		errs.add(CodeInvalidValue, path, "revise must name an agent step")
	case !order.sure(s.Revise, s.ID):
		errs.add(CodeInvalidValue, path, "step %q does not always run before this step", s.Revise)
	default:
		c.validateEditAccess(errs, path, w.Steps[i])
	}
}

func (c configDTO) validateEditAccess(errs *Errors, path string, s Step) {
	for _, candidate := range c.stepCandidates(s) {
		p, ok := c.Profiles[candidate.profile]
		if !ok || canEdit(p.Access) {
			continue
		}
		if candidate.member == "" {
			errs.add(CodeInvalidValue, path, "step %q uses profile %q with access %q; it needs %q or %q", s.ID, candidate.profile, accessOrDefault(p.Access), AccessEdit, AccessEditAndRun)
		} else {
			errs.add(CodeInvalidValue, path, "step %q member %q uses profile %q with access %q; it needs %q or %q", s.ID, candidate.member, candidate.profile, accessOrDefault(p.Access), AccessEdit, AccessEditAndRun)
		}
	}
}

func canEdit(access string) bool {
	return access == AccessEdit || access == AccessEditAndRun
}

func accessOrDefault(a string) string {
	if a == "" {
		return AccessReadOnly
	}
	return a
}

func (c StepContext) validate(errs *Errors, path string, inputs map[string]Input) {
	if c.Touches != nil && c.TouchesInput != nil {
		errs.add(CodeConflict, path, "touches and touches_input are mutually exclusive")
	}
	if err := workflows.ValidateTouches(c.Touches); err != nil {
		errs.add(CodeInvalidPath, joinPath(path, "touches"), "%v", err)
	}
	if c.TouchesInput != nil && inputs[*c.TouchesInput].Type != string(workflows.InputString) {
		errs.add(CodeInvalidValue, joinPath(path, "touches_input"), "touches_input must name a declared string input")
	}
	if c.Evidence != nil && *c.Evidence != "full" && *c.Evidence != workflows.EvidenceReferences {
		errs.add(CodeInvalidValue, joinPath(path, "evidence"), "evidence must be full or references")
	}
}

func isContinuationStatus(f OutputField) bool {
	return f.Name == "status" && f.Type == "string" && f.Required && f.MaxBytes == 10 &&
		len(f.Enum) == 2 && slices.Contains(f.Enum, "done") && slices.Contains(f.Enum, "incomplete")
}

func (o Output) validate(errs *Errors, path string) {
	fieldsPath := joinPath(path, "fields")
	switch {
	case len(o.Fields) == 0:
		errs.add(CodeRequired, fieldsPath, "output needs at least one field")
	case len(o.Fields) > MaxInputs:
		errs.add(CodeTooLarge, fieldsPath, "%d fields declared, more than %d", len(o.Fields), MaxInputs)
	}
	seen := make(map[string]bool, len(o.Fields))
	for i, f := range o.Fields {
		fieldPath := indexPath(fieldsPath, i)
		if seen[f.Name] {
			errs.add(CodeInvalidValue, joinPath(fieldPath, "name"), "field %q is declared more than once", f.Name)
		}
		seen[f.Name] = true
		checkID(errs, joinPath(fieldPath, "name"), f.Name)
		f.input().validate(errs, fieldPath)
	}
	if o.MaxBytes < 0 || o.MaxBytes > MaxHandoffBytes {
		errs.add(CodeTooLarge, joinPath(path, "max_bytes"), "max_bytes %d must be from 1 to %d, or 0 for the default", o.MaxBytes, MaxHandoffBytes)
	}
}

// checkRefs verifies that refs name distinct steps declared before pos that a
// task can run before it.
func checkRefs(errs *Errors, path string, w Workflow, refs []string, pos int, first map[string]int, order ways) {
	seen := make(map[string]bool, len(refs))
	for i, ref := range refs {
		at, known := first[ref]
		switch {
		case seen[ref]:
			errs.add(CodeInvalidValue, indexPath(path, i), "step %q is referenced more than once", ref)
		case !known:
			errs.add(CodeUnknownStep, indexPath(path, i), "unknown step %q", ref)
		case at >= pos:
			errs.add(CodeForwardRef, indexPath(path, i), "step %q is not declared before this step", ref)
		case w.Steps[at].Type == StepDecision:
			errs.add(CodeInvalidValue, indexPath(path, i), "step %q is a decision, which has no answer or evidence", ref)
		case !order.can(ref, w.Steps[pos].ID):
			errs.add(CodeInvalidValue, indexPath(path, i), "step %q never runs in a task that reaches this step", ref)
		}
		seen[ref] = true
	}
}

func forbid(errs *Errors, path, field, stepType string, set bool) {
	if set {
		errs.add(CodeInvalidValue, joinPath(path, field), "%s is not allowed in %s steps", field, stepType)
	}
}

func (in Input) validate(errs *Errors, path string) {
	maxPath := joinPath(path, "max_bytes")
	enumPath := joinPath(path, "enum")
	switch in.Type {
	case InputString:
		switch {
		case in.MaxBytes <= 0:
			errs.add(CodeRequired, maxPath, "string inputs need a positive max_bytes")
		case in.MaxBytes > MaxInputBytes:
			errs.add(CodeTooLarge, maxPath, "max_bytes %d exceeds the limit of %d", in.MaxBytes, MaxInputBytes)
		}
		for i, v := range in.Enum {
			switch {
			case !utf8.ValidString(v):
				errs.add(CodeInvalidValue, indexPath(enumPath, i), "enum value must be valid UTF-8")
			case len(v) > in.MaxBytes:
				errs.add(CodeInvalidValue, indexPath(enumPath, i), "enum value %q is longer than max_bytes", v)
			}
		}
	case InputInteger:
		if in.MaxBytes != 0 {
			errs.add(CodeInvalidValue, maxPath, "max_bytes only applies to string inputs")
		}
		for i, v := range in.Enum {
			if n, err := strconv.ParseInt(v, 10, 64); err != nil || strconv.FormatInt(n, 10) != v {
				errs.add(CodeInvalidValue, indexPath(enumPath, i), "enum value %q is not a canonical decimal integer", v)
			}
		}
	case InputBoolean, InputDecimal:
		if in.MaxBytes != 0 {
			errs.add(CodeInvalidValue, maxPath, "max_bytes only applies to string inputs")
		}
		if len(in.Enum) > 0 {
			errs.add(CodeInvalidValue, enumPath, "enum is not supported for %s inputs", in.Type)
		}
	case "":
		errs.add(CodeRequired, joinPath(path, "type"), "input type is required")
	default:
		errs.add(CodeInvalidValue, joinPath(path, "type"), "unknown input type %q, want %q, %q, %q or %q",
			in.Type, InputString, InputInteger, InputDecimal, InputBoolean)
	}

	if len(in.Enum) > MaxEnum {
		errs.add(CodeTooLarge, enumPath, "enum has %d values, more than %d", len(in.Enum), MaxEnum)
	}
	seen := make(map[string]bool, len(in.Enum))
	for i, v := range in.Enum {
		if seen[v] {
			errs.add(CodeInvalidValue, indexPath(enumPath, i), "enum value %q is listed more than once", v)
		}
		seen[v] = true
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

func (p Profile) validateModels(errs *Errors, path string, adapter Adapter) {
	modelsPath := joinPath(path, "models")
	if p.Model != nil {
		before := len(*errs)
		checkText(errs, joinPath(path, "model"), *p.Model, MaxModelBytes, true)
		if len(*errs) == before && *p.Model != "" && adapter.ValidModel != nil && !adapter.ValidModel(*p.Model) {
			errs.add(CodeInvalidValue, joinPath(path, "model"), "adapter %q does not accept model %q", p.Adapter, *p.Model)
		}
		if p.Models != nil {
			errs.add(CodeConflict, path, "model and models are mutually exclusive")
		}
	}
	switch {
	case p.Models != nil && len(p.Models) == 0:
		errs.add(CodeInvalidValue, modelsPath, "models must contain at least one entry")
	case len(p.Models) > MaxModels:
		errs.add(CodeTooLarge, modelsPath, "models must contain at most %d entries", MaxModels)
	}
	seen := make(map[string]bool)
	for i, model := range p.Models {
		entry := indexPath(modelsPath, i)
		switch {
		case strings.TrimSpace(model) == "":
			errs.add(CodeInvalidValue, entry, "model must not be empty")
		case seen[model]:
			errs.add(CodeConflict, entry, "duplicate model %q", model)
		default:
			before := len(*errs)
			checkText(errs, entry, model, MaxModelBytes, true)
			if len(*errs) == before && adapter.ValidModel != nil && !adapter.ValidModel(model) {
				errs.add(CodeInvalidValue, entry, "adapter %q does not accept model %q", p.Adapter, model)
			}
		}
		seen[model] = true
	}
	if p.ModelStrategy != "" {
		strategyPath := joinPath(path, "model_strategy")
		switch {
		case p.ModelStrategy != workflows.ModelFallback && p.ModelStrategy != workflows.ModelRotate:
			errs.add(CodeInvalidValue, strategyPath, "model_strategy must be fallback or rotate")
		case len(p.Models) < 2:
			errs.add(CodeInvalidValue, strategyPath, "model_strategy requires at least two models")
		}
	}
}
