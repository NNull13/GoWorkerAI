package manifest

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func (c configDTO) validateWorkflow(errs *Errors, path string, w Workflow) {
	checkDescription(errs, joinPath(path, "description"), w.Description, MaxWorkflowDescriptionChars)

	projectsPath := joinPath(path, "projects")
	if len(w.Projects) == 0 && len(c.Projects) > 0 {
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
		checkDescription(errs, joinPath(inputPath, "description"), w.Inputs[name].Description, MaxInputDescriptionChars)
	}

	if w.StartsFrom != "" {
		if in, ok := w.Inputs[w.StartsFrom]; !ok || in.Type != string(workflows.InputString) || !in.Required {
			errs.add(CodeInvalidValue, joinPath(path, "starts_from"), "must name a required string input")
		}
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
	order.hidden = hiddenInBranches(flat)
	// first maps each step ID to the position where it is first declared. From
	// here on the steps are in one list.
	first := make(map[string]int, len(flat))
	w.Steps = make([]Step, len(flat))
	for i, s := range flat {
		w.Steps[i] = c.withOutput(s.Step)
		if _, ok := first[s.ID]; !ok && s.ID != "" {
			first[s.ID] = i
		}
	}
	validateBranchIDs(errs, flat, stepsPath)
	for i, s := range flat {
		c.validateStep(errs, w, i, s, first, order)
	}
	if order.flow.Decides() {
		c.validateWays(errs, flat, order)
	}
}

// withOutput returns the step with what it hands over, which for some types does
// not come from the manifest.
func (c configDTO) withOutput(s Step) Step {
	switch s.Type {
	case StepTool, StepAction:
		s.Output = c.toolOutput(s)
	case StepWorkflow, StepParallel:
		s.Output = sendOutput(s)
	}
	return s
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

	s.validateKeys(errs, path)
	s.validateFixAttempts(errs, path, nextIsCheck)
	c.validateImplicitCheck(errs, path, w, s, first, nextIsCheck)
	s.validateRevisions(errs, path)
	if s.Revise != "" {
		validateRevise(errs, joinPath(path, "revise"), w, pos, s, first, order)
	}
	s.validatePolicy(errs, joinPath(path, "policy"))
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
		validateRework(errs, joinPath(path, "rework"), w, pos, s, first, order)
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
		c.validateAgent(errs, path, w, pos, s, first, order)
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
		for i, ref := range s.Of {
			if at, ok := first[ref]; ok && at < order.outer {
				errs.add(CodeInvalidValue, indexPath(ofPath, i), "step %q is outside this branch; an approval in a branch reviews the steps of that branch", ref)
			}
		}
	case StepDecision:
		forbid(errs, path, "profile", s.Type, s.Profile != "")
		forbid(errs, path, "prompt", s.Type, s.Prompt != "")
		forbid(errs, path, "from", s.Type, len(s.From) > 0)
		forbid(errs, path, "of", s.Type, len(s.Of) > 0)
		validateDecision(errs, w, at, first, order)
	case StepParallel:
		c.validateParallel(errs, w, pos, at, order)
	case StepWorkflow:
		c.validateSend(errs, path, w, pos, s, first, order)
	case StepTool:
		c.validateToolStep(errs, path, w, pos, s, first, order)
	case StepAction:
		c.validateAction(errs, path, w, pos, s, first, order)
	case "":
		errs.add(CodeRequired, joinPath(path, "type"), "step type is required")
	default:
		errs.add(CodeInvalidValue, joinPath(path, "type"), "unknown step type %q, want %q, %q, %q, %q, %q, %q, %q or %q",
			s.Type, StepAgent, StepCheck, StepTool, StepAction, StepWorkflow, StepParallel, StepApproval, StepDecision)
	}
}

// validateKeys rejects the keys that belong to another type of step.
func (s Step) validateKeys(errs *Errors, path string) {
	if s.FreshSession != nil && s.Type != StepAgent {
		errs.add(CodeInvalidValue, joinPath(path, "fresh_session"), "fresh_session is only valid on an agent step")
	}
	if s.AllowEmpty != nil && s.Type != StepAgent {
		errs.add(CodeInvalidValue, joinPath(path, "allow_empty"), "allow_empty is only valid on an agent step")
	}
	if s.Type != StepAgent {
		forbid(errs, path, "asks", s.Type, s.Asks)
		forbid(errs, path, "check", s.Type, s.Check != nil)
		forbid(errs, path, "role", s.Type, s.Role != "")
		forbid(errs, path, "cross_provider", s.Type, s.CrossProvider != nil)
	}

	if s.Asks && s.Wake != nil {
		errs.add(CodeConflict, joinPath(path, "asks"), "a step with wake launches tasks and cannot ask; let an earlier step ask")
	}
	if s.Type != StepTool {
		forbid(errs, path, "tool", s.Type, s.Tool != "")
	}
	if s.Type != StepAction {
		forbid(errs, path, "action", s.Type, s.Action != "")
		forbid(errs, path, "approval", s.Type, s.Approval != "")
		forbid(errs, path, "ask_when", s.Type, s.AskWhen != nil)
	}
	if s.Type != StepWorkflow {
		forbid(errs, path, "workflow", s.Type, s.Workflow != "")
		forbid(errs, path, "project", s.Type, s.Project != "")
		forbid(errs, path, "for_each", s.Type, s.ForEach != "")
		forbid(errs, path, "wait", s.Type, s.Wait != nil)
	}
	if s.Type != StepParallel {
		forbid(errs, path, "branches", s.Type, s.Branches != nil)
	}
	if s.Type != StepTool && s.Type != StepWorkflow && s.Type != StepAction {
		forbid(errs, path, "with", s.Type, len(s.With) > 0)
		if s.Type != StepParallel {
			forbid(errs, path, "on_failure", s.Type, s.OnFailure != "")
		}
	}
	if s.Type != StepDecision {
		forbid(errs, path, "paths", s.Type, len(s.Paths) > 0)
		forbid(errs, path, "else", s.Type, s.Else != nil)
		forbid(errs, path, "unknown", s.Type, s.Unknown != "")
	}
}

func (s Step) validateFixAttempts(errs *Errors, path string, nextIsCheck bool) {
	if s.MaxFixAttempts != nil {
		fixPath := joinPath(path, "max_fix_attempts")
		if *s.MaxFixAttempts < 1 || *s.MaxFixAttempts > 5 {
			errs.add(CodeInvalidValue, fixPath, "max_fix_attempts must be from 1 to 5")
		}
		if s.Type != StepAgent || (!nextIsCheck && !s.hasImplicitCheck()) {
			errs.add(CodeInvalidValue, fixPath, "max_fix_attempts is only valid on an agent step immediately followed by a check step or with check: true")
		}
	}
}

// validateImplicitCheck checks the check step that check: true adds.
func (c configDTO) validateImplicitCheck(errs *Errors, path string, w Workflow, s Step, first map[string]int, nextIsCheck bool) {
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
}

func (s Step) validateRevisions(errs *Errors, path string) {
	if s.MaxRevisions != nil {
		revisionsPath := joinPath(path, "max_revisions")
		if *s.MaxRevisions < 1 || *s.MaxRevisions > 5 {
			errs.add(CodeInvalidValue, revisionsPath, "max_revisions must be from 1 to 5")
		}
		if s.Type != StepApproval {
			errs.add(CodeInvalidValue, revisionsPath, "max_revisions is only valid on an approval step")
		}
	}
}

func (s Step) validatePolicy(errs *Errors, path string) {
	switch {
	case s.Policy == "":
	case s.Type != StepApproval:
		errs.add(CodeInvalidValue, path, "policy is only valid on an approval step")
	case s.Policy != workflows.ApprovalAlways && s.Policy != workflows.ApprovalByRisk && s.Policy != workflows.ApprovalNever:
		errs.add(CodeInvalidValue, path, "unknown policy %q, want %q, %q or %q",
			s.Policy, workflows.ApprovalAlways, workflows.ApprovalByRisk, workflows.ApprovalNever)
	}
}

// validateAgent checks what only an agent step declares.
func (c configDTO) validateAgent(errs *Errors, path string, w Workflow, pos int, s Step, first map[string]int, order ways) {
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
		c.validateCrossProvider(errs, joinPath(path, "cross_provider"), w.Steps[order.outer:pos], s, candidates, order)
	}
	checkText(errs, joinPath(path, "prompt"), s.Prompt, MaxPromptBytes, false)
	checkRefs(errs, joinPath(path, "from"), w, s.From, pos, first, order)
}

// validateCheckProjects wants a check command in some project of the workflow.
// The tasks of the others leave the check step out, and Warnings names them.
func (c configDTO) validateCheckProjects(errs *Errors, path string, w Workflow) {
	if slices.ContainsFunc(w.Projects, func(id string) bool { return len(c.Projects[id].Check.Argv) > 0 }) {
		return
	}
	for _, id := range w.Projects {
		if hasKey(c.Projects, id) {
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
	for _, e := range slices.Backward(earlier) {
		if e.Type == StepParallel && order.can(e.ID, s.ID) && c.branchesEdit(e) {
			errs.add(CodeInvalidValue, path, "cross_provider cannot tell which provider made the changes of the parallel step %q; review them in its branches", e.ID)
			return
		}
		// Paths can bring several editors here, up to one that always runs.
		if e.Type != StepAgent || !order.can(e.ID, s.ID) {
			continue
		}
		editors := c.stepCandidates(e)
		if !slices.ContainsFunc(editors, func(editor stepCandidate) bool {
			return workflows.CanEdit(c.Profiles[editor.profile].Access)
		}) {
			continue
		}
		for _, editor := range editors {
			profile, ok := c.Profiles[editor.profile]
			// Whichever adapter makes the change, another one has to review it.
			if !ok || !slices.ContainsFunc(profile.adapters(), func(adapter string) bool {
				return !slices.ContainsFunc(reviewers, func(reviewer stepCandidate) bool {
					p, known := c.Profiles[reviewer.profile]
					return known && slices.ContainsFunc(p.adapters(), func(name string) bool { return name != adapter })
				})
			}) {
				continue
			}
			if editor.member == "" {
				errs.add(CodeInvalidValue, path, "no cross-provider reviewer for profile %q", editor.profile)
			} else {
				errs.add(CodeInvalidValue, path, "no cross-provider reviewer for member %q", editor.member)
			}
		}
		if order.sure(e.ID, s.ID) {
			return
		}
		found = true
	}
	if !found {
		where := ""
		if order.outer > 0 {
			where = " in the same branch"
		}
		errs.add(CodeInvalidValue, path, "cross_provider requires an earlier edit-capable agent step%s", where)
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
	case order.crosses(s.Judge, first):
		errs.add(CodeInvalidValue, path, crossesBranch, "judge", s.Judge)
		return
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

// validateRevise checks that revise names an earlier agent step.
func validateRevise(errs *Errors, path string, w Workflow, pos int, s Step, first map[string]int, order ways) {
	if s.Type != StepApproval {
		errs.add(CodeInvalidValue, path, "revise is only valid on an approval step")
		return
	}
	i, ok := first[s.Revise]
	switch {
	case order.crosses(s.Revise, first):
		errs.add(CodeInvalidValue, path, crossesBranch, "revise", s.Revise)
	case !ok:
		errs.add(CodeUnknownStep, path, "unknown step %q", s.Revise)
	case i >= pos:
		errs.add(CodeForwardRef, path, "step %q is not declared before this step", s.Revise)
	case w.Steps[i].Type != StepAgent:
		errs.add(CodeInvalidValue, path, "revise must name an agent step")
	case !order.sure(s.Revise, s.ID):
		errs.add(CodeInvalidValue, path, "step %q does not always run before this step", s.Revise)
	case actsBetween(w, i, pos) != "":
		errs.add(CodeInvalidValue, path, goesBackOverAction, s.Revise, actsBetween(w, i, pos))
	}
}

func (c configDTO) validateEditAccess(errs *Errors, path string, s Step) {
	for _, candidate := range c.stepCandidates(s) {
		p, ok := c.Profiles[candidate.profile]
		if !ok || workflows.CanEdit(p.Access) {
			continue
		}
		if candidate.member == "" {
			errs.add(CodeInvalidValue, path, "step %q uses profile %q with access %q; it needs %q or %q", s.ID, candidate.profile, accessOrDefault(p.Access), AccessEdit, AccessEditAndRun)
		} else {
			errs.add(CodeInvalidValue, path, "step %q member %q uses profile %q with access %q; it needs %q or %q", s.ID, candidate.member, candidate.profile, accessOrDefault(p.Access), AccessEdit, AccessEditAndRun)
		}
	}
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
	validateOutputFields(errs, joinPath(path, "fields"), o.Fields, true)
	if o.MaxBytes < 0 || o.MaxBytes > MaxHandoffBytes {
		errs.add(CodeTooLarge, joinPath(path, "max_bytes"), "max_bytes %d must be from 1 to %d, or 0 for the default", o.MaxBytes, MaxHandoffBytes)
	}
}

func validateOutputFields(errs *Errors, fieldsPath string, fields []OutputField, allowLists bool) {
	switch {
	case len(fields) == 0:
		errs.add(CodeRequired, fieldsPath, "output needs at least one field")
	case len(fields) > MaxInputs:
		errs.add(CodeTooLarge, fieldsPath, "%d fields declared, more than %d", len(fields), MaxInputs)
	}
	seen := make(map[string]bool, len(fields))
	for i, f := range fields {
		fieldPath := indexPath(fieldsPath, i)
		if seen[f.Name] {
			errs.add(CodeInvalidValue, joinPath(fieldPath, "name"), "field %q is declared more than once", f.Name)
		}
		seen[f.Name] = true
		checkID(errs, joinPath(fieldPath, "name"), f.Name)
		if allowLists && f.Type == string(workflows.InputList) {
			if f.MaxItems < 1 || f.MaxItems > workflows.MaxSendItems {
				errs.add(CodeInvalidValue, joinPath(fieldPath, "max_items"), "max_items must be from 1 to %d", workflows.MaxSendItems)
			}
			if f.MaxBytes != 0 || len(f.Enum) != 0 {
				errs.add(CodeInvalidValue, fieldPath, "a list takes neither max_bytes nor enum")
			}
			validateOutputFields(errs, joinPath(fieldPath, "fields"), f.Fields, false)
		} else {
			if f.MaxItems != 0 || f.Fields != nil {
				errs.add(CodeInvalidValue, fieldPath, "max_items and fields apply only to list outputs")
			}
			f.input().validate(errs, fieldPath)
		}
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
			errs.add(CodeUnknownStep, indexPath(path, i), "%s", order.unknown(ref))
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

func sendOutput(s Step) *Output {
	each := s.ForEach
	if s.Type == StepParallel {
		each = s.ID
	}
	schema := (workflows.Send{ForEach: each, Wait: s.Wait}).Output()
	out := &Output{MaxBytes: schema.MaxBytes}
	for _, field := range schema.Fields {
		out.Fields = append(out.Fields, OutputField{Name: field.Name, Type: string(field.Type), MaxBytes: field.MaxBytes, MaxItems: field.MaxItems})
	}
	return out
}

func (c configDTO) validateSend(errs *Errors, path string, parent Workflow, pos int, s Step, first map[string]int, order ways) {
	forbid(errs, path, "profile", s.Type, s.Profile != "")
	forbid(errs, path, "prompt", s.Type, s.Prompt != "")
	forbid(errs, path, "from", s.Type, len(s.From) != 0)
	forbid(errs, path, "of", s.Type, len(s.Of) != 0)
	failure := joinPath(path, "on_failure")
	switch {
	case s.OnFailure == "":
	case s.Wait != nil && !*s.Wait:
		errs.add(CodeInvalidValue, failure, "on_failure requires waiting for the tasks")
	case s.OnFailure != onFailureContinue && s.OnFailure != onFailureStop:
		errs.add(CodeInvalidValue, failure, "on_failure must be stop or continue")
	}
	target, ok := c.Workflows[s.Workflow]
	if !ok {
		errs.add(CodeInvalidValue, joinPath(path, "workflow"), "unknown workflow %q", s.Workflow)
		return
	}
	projects := parent.Projects
	if s.Project != "" {
		projects = []string{s.Project}
	}
	for _, project := range projects {
		if !slices.Contains(target.Projects, project) {
			errs.add(CodeInvalidValue, joinPath(path, "project"), "workflow %q does not run on project %q", s.Workflow, project)
		}
	}
	var itemFields []OutputField
	if s.ForEach != "" {
		source, name, ok := workflows.CutStepField(s.ForEach)
		index, found := first[source]
		if ok && found && index < pos && order.sure(source, s.ID) {
			producer := parent.Steps[index]
			if producer.Type == StepAgent && producer.Output != nil {
				for _, field := range producer.Output.Fields {
					if field.Name == name && field.Type == string(workflows.InputList) {
						itemFields = field.Fields
						break
					}
				}
			}
		}
		if itemFields == nil {
			errs.add(CodeInvalidValue, joinPath(path, "for_each"), "%q must name a list field of an earlier agent step that always runs before this step", s.ForEach)
		}
	}
	with := joinPath(path, "with")
	for _, name := range sortedKeys(s.With) {
		if _, declared := target.Inputs[name]; !declared {
			errs.add(CodeInvalidValue, joinPath(with, name), "workflow %q does not take %q", s.Workflow, name)
		}
	}
	for _, name := range sortedKeys(target.Inputs) {
		field := target.Inputs[name]
		value, explicit := s.With[name]
		at := joinPath(with, name)
		switch {
		case !explicit:
			if own := parent.Inputs[name]; own.Type == field.Type && field.Required && !own.Required {
				errs.add(CodeInvalidValue, at, optionalSource, name, s.Workflow, workflows.InputField+name)
			} else if own.Type != field.Type && field.Required {
				errs.add(CodeRequired, at, "supply %q for workflow %q, or declare a task input of type %s with the same name", name, s.Workflow, field.Type)
			}
		case (value.From == "") == (value.Value == nil):
			errs.add(CodeInvalidValue, at, "say either from or value")
		case value.Value != nil:
			raw := fmt.Appendf(nil, `{"field":%s}`, value.Value)
			schema := []workflows.Input{{Name: "field", Type: workflows.InputType(field.Type), MaxBytes: field.MaxBytes, Enum: field.Enum}}
			if _, err := workflows.ValidateObject("value", schema, raw, workflows.MaxInputsPayloadBytes); err != nil {
				errs.add(CodeInvalidValue, at, "value does not match target input %q: %v", name, err)
			}
		default:
			kind, problem := sendSourceKind(parent, pos, s, value.From, first, order, itemFields)
			if problem != "" {
				errs.add(CodeInvalidValue, at, "%s", problem)
			} else if kind != field.Type {
				errs.add(CodeInvalidValue, at, "%q takes %s, and %s is %s", name, field.Type, value.From, kind)
			} else if field.Required && maybeMissing(parent, s, value.From, first, itemFields) {
				errs.add(CodeInvalidValue, at, optionalSource, name, s.Workflow, value.From)
			}
		}
	}
}

// optionalSource refuses a value that a task can lack where the target needs one.
const optionalSource = "%q is required by workflow %q, and %s is optional: make it required"

// maybeMissing reports whether what a send reads, which exists, is optional.
func maybeMissing(parent Workflow, s Step, from string, first map[string]int, fields []OutputField) bool {
	if name, ok := strings.CutPrefix(from, workflows.InputField); ok {
		return !parent.Inputs[name].Required
	}
	name, ok := strings.CutPrefix(from, "item.")
	if !ok || s.ForEach == "" {
		var source string
		source, name, _ = workflows.CutStepField(from)
		at, known := first[source]
		if _, whole := first[from]; whole || !known {
			return false
		}
		if t := parent.Steps[at].Type; t == StepWorkflow || t == StepParallel {
			return false // Their results always have all the fields.
		}
		fields = parent.Steps[at].Output.Fields
	}
	return slices.ContainsFunc(fields, func(f OutputField) bool { return f.Name == name && !f.Required })
}

// sendWarnings names the values that a workflow step passes on and the input of
// the target can refuse, which would only show when the step runs.
func sendWarnings(c workflows.Catalog) []string {
	var warnings []string
	for _, id := range sortedKeys(c.Workflows) {
		flow := c.Workflows[id]
		steps := workflows.Workflow{Inputs: flow.Inputs, Steps: flow.AllSteps()}
		for _, step := range steps.Steps {
			if step.Kind != workflows.StepWorkflow {
				continue
			}
			for _, input := range c.Workflows[step.Send.Workflow].Inputs {
				value := step.ToolValue(input.Name)
				source, ok := sentField(steps, step, value.From)
				if !ok || source.Type != input.Type {
					continue
				}
				if why := mayRefuse(source, input); why != "" {
					warnings = append(warnings, fmt.Sprintf("workflow %s step %s: %s %s input %s of workflow %s", id, step.ID, value.From, why, input.Name, step.Send.Workflow))
				}
			}
		}
	}
	return warnings
}

// sentField returns the declaration of the field that a send reads. The whole
// answer of a step and the names of the task have none.
func sentField(flow workflows.Workflow, step workflows.Step, from string) (workflows.Input, bool) {
	if name, ok := strings.CutPrefix(from, workflows.InputField); ok {
		return fieldNamed(flow.Inputs, name)
	}
	if name, ok := strings.CutPrefix(from, "item."); ok && step.Send.ForEach != "" {
		list, _ := handedOver(flow, step.Send.ForEach)
		return fieldNamed(list.Fields, name)
	}
	return handedOver(flow, from)
}

// handedOver returns the declaration of a field written as STEP.FIELD.
func handedOver(flow workflows.Workflow, from string) (workflows.Input, bool) {
	_, _, whole := flow.Step(from)
	source, name, _ := workflows.CutStepField(from)
	step, _, _ := flow.Step(source)
	if whole || step.Output == nil {
		return workflows.Input{}, false
	}
	return fieldNamed(step.Output.Fields, name)
}

func fieldNamed(fields []workflows.Input, name string) (workflows.Input, bool) {
	i := slices.IndexFunc(fields, func(f workflows.Input) bool { return f.Name == name })
	if i < 0 {
		return workflows.Input{}, false
	}
	return fields[i], true
}

// mayRefuse says why input does not take every value of source, which has its
// type, or returns nothing.
func mayRefuse(source, input workflows.Input) string {
	var refused []string
	for _, value := range source.Enum {
		if len(input.Enum) > 0 && !slices.Contains(input.Enum, value) || input.Type == workflows.InputString && len(value) > input.MaxBytes {
			refused = append(refused, strconv.Quote(value))
		}
	}
	switch {
	case len(refused) > 0:
		return "can be " + strings.Join(refused, ", ") + ", which is not accepted by"
	case len(source.Enum) > 0:
		return ""
	case len(input.Enum) > 0:
		return "can be any value, and an enum limits"
	case source.MaxBytes > input.MaxBytes:
		return fmt.Sprintf("can have %d bytes, more than the %d of", source.MaxBytes, input.MaxBytes)
	}
	return ""
}

func sendSourceKind(parent Workflow, pos int, s Step, from string, first map[string]int, order ways, fields []OutputField) (string, string) {
	if name, ok := strings.CutPrefix(from, "item."); ok && s.ForEach != "" {
		if _, problem := sourceKind(parent, pos, s.ID, from, first, order); problem == "" {
			return "", fmt.Sprintf("%q is ambiguous with a step ID; rename that step to use item fields here", from)
		}
		for _, field := range fields {
			if field.Name == name {
				return field.Type, ""
			}
		}
		return "", fmt.Sprintf("the list item has no field %q", name)
	}
	return sourceKind(parent, pos, s.ID, from, first, order)
}
