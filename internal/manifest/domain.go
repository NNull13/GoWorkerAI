package manifest

import (
	"cmp"
	"encoding/base64"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/rules"
	"github.com/NNull13/GoWorkerAI/v2/internal/skills"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Catalog maps c to domain types. The configDTO must come from Load or Parse,
// or have been checked with Validate, so durations are well formed; a
// malformed duration is returned as an error rather than guessed. Missing
// timeouts take their defaults, as in normalization. c is not modified.
func (c configDTO) Catalog() (workflows.Catalog, error) {
	cat := workflows.Catalog{
		MaxSlots:    dispatchLimit(c.MaxSlots),
		KeepAwake:   c.KeepAwake == nil || *c.KeepAwake,
		Language:    c.Language,
		Tools:       make([]workflows.Tool, 0, len(c.Tools)),
		Executables: maps.Clone(c.Executables),
		Projects:    make(map[string]workflows.Project, len(c.Projects)),
		Profiles:    make(map[string]workflows.Profile, len(c.Profiles)),
		Workflows:   make(map[string]workflows.Workflow, len(c.Workflows)),
		Team:        make(map[string]workflows.TeamMember, len(c.Team)),
	}
	for _, tool := range c.Tools {
		d, err := tool.domain()
		if err != nil {
			return workflows.Catalog{}, err
		}
		cat.Tools = append(cat.Tools, d)
	}
	var err error
	if cat.Rails, err = c.Rails.catalog("rails"); err != nil {
		return workflows.Catalog{}, err
	}
	cat.Webhooks = c.Webhooks.domain()
	if cat.Retention, err = c.Retention.domain(); err != nil {
		return workflows.Catalog{}, err
	}
	if c.Approvals.Timeout != "" && cat.Rails.Approval.Timeout == 0 {
		if cat.Rails.Approval.Timeout, err = parseDuration("approvals.timeout", c.Approvals.Timeout, 0); err != nil {
			return workflows.Catalog{}, err
		}
	}

	for _, id := range sortedKeys(c.Projects) {
		if cat.Projects[id], err = c.Projects[id].domain(id); err != nil {
			return workflows.Catalog{}, err
		}
	}

	for _, id := range sortedKeys(c.Profiles) {
		if cat.Profiles[id], err = c.profile(id); err != nil {
			return workflows.Catalog{}, err
		}
	}

	for _, id := range sortedKeys(c.Workflows) {
		w := c.Workflows[id].domain(id, cat.Profiles)
		if w.Rails, err = c.Workflows[id].Rails.catalog(joinPath(joinPath("workflows", id), "rails")); err != nil {
			return workflows.Catalog{}, err
		}
		setToolOutputs(cat, w.Steps)
		cat.Workflows[id] = w
	}
	if len(c.Triggers) > 0 {
		cat.Triggers = make(map[string]workflows.Trigger, len(c.Triggers))
		for _, id := range sortedKeys(c.Triggers) {
			t := c.Triggers[id].normalized()
			trigger, err := t.compile(cat.Workflows[t.Target.Workflow], cat.Workflows[t.After])
			if err != nil {
				return workflows.Catalog{}, fmt.Errorf("trigger %s: %w", id, err)
			}
			cat.Triggers[id] = trigger
		}
	}
	for _, name := range sortedKeys(c.Team) {
		m := c.Team[name]
		cat.Team[name] = workflows.TeamMember{
			Name:        name,
			Profile:     m.Profile,
			Role:        m.Role,
			Description: m.Description,
			MaxParallel: dispatchLimit(m.MaxParallel),
		}
	}
	return cat, nil
}

func setToolOutputs(cat workflows.Catalog, steps []workflows.Step) {
	for i, step := range steps {
		find := cat.ToolByName
		if step.Kind == workflows.StepAction {
			find = cat.ActionByName
		}
		if tool, ok := find(step.Tool); ok && step.Tool != "" {
			steps[i].Output = workflows.ToolOutput(tool, step.GoOn)
		}
		for _, branch := range step.Parallel {
			setToolOutputs(cat, branch.Steps)
		}
	}
}

func (p Project) domain(id string) (workflows.Project, error) {
	path := joinPath("projects", id)
	setup, err := p.Setup.domain(joinPath(path, "setup"))
	if err != nil {
		return workflows.Project{}, err
	}
	check, err := p.Check.domain(joinPath(path, "check"))
	if err != nil {
		return workflows.Project{}, err
	}
	var lint workflows.Command
	if p.Check.Lint != nil {
		if lint, err = p.Check.Lint.domain(joinPath(path, "check.lint")); err != nil {
			return workflows.Project{}, err
		}
	}
	rails, err := p.Rails.catalog(joinPath(path, "rails"))
	if err != nil {
		return workflows.Project{}, err
	}
	return workflows.Project{ID: id, Root: p.Root, BaseBranch: p.BaseBranch, Setup: setup, Check: check, Lint: lint, MaxParallel: dispatchLimit(p.MaxParallel), Rails: rails}, nil
}

// profile maps one profile, with its skills and the executable of its adapter.
func (c configDTO) profile(id string) (workflows.Profile, error) {
	p := c.Profiles[id]
	timeout, err := parseDuration(joinPath(joinPath("profiles", id), "timeout"), p.Timeout, DefaultProfileTimeout)
	if err != nil {
		return workflows.Profile{}, err
	}
	resolved, err := c.resolveSkills(p.Skills)
	if err != nil {
		return workflows.Profile{}, err
	}
	model, strategy := "", p.ModelStrategy
	models := cloneStrings(p.Models)
	switch {
	case len(models) > 0:
		model = models[0]
	case p.Model != nil && *p.Model != "":
		model = *p.Model
		models = []string{model}
	}
	if len(models) > 1 && strategy == "" {
		strategy = workflows.ModelFallback
	}
	var alternates []workflows.Choice
	for _, alternate := range p.Alternates {
		alternates = append(alternates, workflows.Choice{Adapter: alternate.Adapter, Model: alternate.Model, Executable: c.Executables[alternate.Adapter]})
	}
	adapterStrategy := p.AdapterStrategy
	if len(alternates) > 0 && adapterStrategy == "" {
		adapterStrategy = workflows.ModelFallback
	}
	profile := workflows.Profile{
		Skills:          resolved,
		ID:              id,
		Tools:           cloneStrings(p.Tools),
		Adapter:         p.Adapter,
		Model:           model,
		Models:          models,
		ModelStrategy:   strategy,
		Effort:          p.Effort,
		Alternates:      alternates,
		AdapterStrategy: adapterStrategy,
		Instructions:    p.Instructions,
		Timeout:         timeout,
		Isolation:       p.Isolation,
		Access:          p.Access,
		Network:         p.Network,
		Executable:      c.Executables[p.Adapter],
	}
	if p.MaxContinues != nil {
		profile.MaxContinues = *p.MaxContinues
	}
	if p.MaxTurns != nil {
		profile.MaxTurns = *p.MaxTurns
	}
	if p.MaxOutputBytes != nil {
		profile.MaxOutputBytes = *p.MaxOutputBytes
	}
	return profile, nil
}

// resolveSkills returns the content of the named skills.
func (c configDTO) resolveSkills(names []string) ([]skills.Skill, error) {
	var resolved []skills.Skill
	for _, name := range names {
		source := c.Skills[name]
		value := skills.Skill{Name: name, Description: source.Description}
		for _, f := range source.Files {
			data, err := base64.StdEncoding.DecodeString(f.Data)
			if err != nil {
				return nil, err
			}
			value.Files = append(value.Files, skills.File{Path: f.Path, Data: data})
		}
		resolved = append(resolved, value)
	}
	return resolved, nil
}

func (cmd Command) domain(path string) (workflows.Command, error) {
	if len(cmd.Argv) == 0 {
		return workflows.Command{}, nil
	}
	timeout, err := parseDuration(joinPath(path, "timeout"), cmd.Timeout, DefaultCheckTimeout)
	if err != nil {
		return workflows.Command{}, err
	}
	out := workflows.Command{Argv: cloneStrings(cmd.Argv), Timeout: timeout, Format: cmd.Format}
	if cmd.MaxParallel != nil {
		out.MaxParallel = *cmd.MaxParallel
	}
	return out, nil
}

func (w Workflow) domain(id string, profiles map[string]workflows.Profile) workflows.Workflow {
	out := workflows.Workflow{
		ID:           id,
		Description:  w.Description,
		FreshSession: w.FreshSession,
		StartsFrom:   w.StartsFrom,
		Projects:     cloneStrings(w.Projects),
		Inputs:       make([]workflows.Input, 0, len(w.Inputs)),
		Steps:        make([]workflows.Step, 0, len(w.Steps)),
	}
	for _, name := range sortedKeys(w.Inputs) {
		in := w.Inputs[name]
		out.Inputs = append(out.Inputs, workflows.Input{
			Name:        name,
			Description: in.Description,
			Type:        workflows.InputType(in.Type),
			Required:    in.Required,
			MaxBytes:    in.MaxBytes,
			Enum:        cloneStrings(in.Enum),
		})
	}
	flat := w.flat("")
	implicitChecks, read := make(map[string]string), make(map[string]bool)
	for _, s := range w.withBranches("") {
		reads := s.Paths
		if s.AskWhen != nil {
			reads = append(slices.Clone(reads), StepPath{Rules: s.AskWhen.Rules})
		}
		for _, p := range reads {
			for _, rule := range p.Rules {
				if step, _, ok := workflows.CutStepField(rule.Field); ok && !strings.HasPrefix(rule.Field, workflows.InputField) {
					read[step] = true
				}
			}
		}
	}
	for _, s := range flat {
		if s.hasImplicitCheck() {
			implicitChecks[s.ID] = s.ID + implicitCheckSuffix
		}
	}
	for _, s := range flat {
		step := s.domain(profiles[s.Profile])
		step.In = s.in
		for _, branch := range s.Branches {
			local := Workflow{Steps: branch.Steps}
			step.Parallel = append(step.Parallel, workflows.ParallelBranch{Name: branch.Name, Label: branch.Label, Steps: local.domain("", profiles).Steps})
		}
		for _, ref := range s.Of {
			step.Of = append(step.Of, ref)
			if checkID, ok := implicitChecks[ref]; ok {
				step.Of = append(step.Of, checkID)
			}
		}
		step.Unsure = read[s.ID]
		out.Steps = append(out.Steps, step)
		if step.Check {
			out.Steps = append(out.Steps, workflows.Step{ID: implicitChecks[s.ID], Kind: workflows.StepCheck, In: s.in})
		}
	}
	return out
}

// domain maps a step on its own. The workflow adds what depends on other steps.
func (s Step) domain(profile workflows.Profile) workflows.Step {
	step := workflows.Step{
		ID:            s.ID,
		Kind:          workflows.StepKind(s.Type),
		Profile:       s.Profile,
		Role:          s.Role,
		CrossProvider: s.CrossProvider != nil && *s.CrossProvider,
		Check:         s.hasImplicitCheck(),
		Asks:          s.Asks,
		Prompt:        s.Prompt,
		From:          cloneStrings(s.From),
	}
	if s.Type == StepParallel {
		step.Send = &workflows.Send{ForEach: s.ID, OnFailure: s.OnFailure}
		step.Output = step.Send.Output()
	}
	step.CompletionStatus = s.Type == StepAgent && profile.MaxContinues > 0
	if s.FreshSession != nil {
		step.FreshSession = *s.FreshSession
	}
	step.AllowEmpty = s.AllowEmpty != nil && *s.AllowEmpty
	if s.Context != nil {
		step.Context = s.Context.domain()
	}
	if s.Output != nil {
		step.Output = s.Output.domain()
	}
	if s.MaxFixAttempts != nil {
		step.MaxFixAttempts = *s.MaxFixAttempts
	}
	if s.MaxRevisions != nil {
		step.MaxRevisions = *s.MaxRevisions
	}
	step.Revise, step.Policy, step.Judge = s.Revise, s.Policy, s.Judge
	if s.Wake != nil {
		step.Wake = s.Wake.normalized().domain()
	}
	if s.Rework != nil {
		step.Rework = s.Rework.normalized().domain()
	}
	if s.Type == StepWorkflow {
		step.Send = &workflows.Send{Workflow: s.Workflow, Project: s.Project, ForEach: s.ForEach, Wait: s.Wait, OnFailure: s.OnFailure}
		step.Output = step.Send.Output()
	}
	if s.Type == StepTool || s.Type == StepAction {
		step.Tool, step.GoOn = s.Tool+s.Action, s.OnFailure == onFailureContinue
	}
	if s.Type == StepAction {
		step.Ask = cmp.Or(s.Approval, workflows.AskAlways)
		if s.AskWhen != nil {
			step.AskWhen = rules.Set{Match: s.AskWhen.Match, Rules: slices.Clone(s.AskWhen.Rules)}
		}
	}
	if s.Type == StepTool || s.Type == StepWorkflow || s.Type == StepAction {
		for name, value := range s.With {
			if step.With == nil {
				step.With = make(map[string]workflows.Value, len(s.With))
			}
			step.With[name] = workflows.Value{From: value.From, Fixed: slices.Clone(value.Value)}
		}
	}
	if s.Type == StepDecision {
		step.Decision = s.decision()
	}
	return step
}

func (c StepContext) domain() *workflows.StepContext {
	ctx := workflows.StepContext{Touches: cloneStrings(c.Touches)}
	if c.TouchesInput != nil {
		ctx.TouchesInput = *c.TouchesInput
	}
	if c.Evidence != nil {
		ctx.Evidence = *c.Evidence
	}
	return &ctx
}

func (o Output) domain() *workflows.Output {
	out := workflows.Output{MaxBytes: o.MaxBytes}
	for _, f := range o.Fields {
		out.Fields = append(out.Fields, f.domain())
	}
	return &out
}

func (f OutputField) domain() workflows.Input {
	field := workflows.Input{Name: f.Name, Type: workflows.InputType(f.Type), Required: f.Required,
		MaxBytes: f.MaxBytes, Enum: cloneStrings(f.Enum), MaxItems: f.MaxItems}
	for _, item := range f.Fields {
		field.Fields = append(field.Fields, item.domain())
	}
	return field
}

const implicitCheckSuffix = ".check"

func (s Step) hasImplicitCheck() bool {
	return s.Type == StepAgent && s.Check != nil && *s.Check
}

func parseDuration(path, s string, def time.Duration) (time.Duration, error) {
	if s == "" {
		return def, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("config: %s: %w", path, err)
	}
	return d, nil
}

func dispatchLimit(limit *int) int {
	if limit == nil {
		return 1
	}
	return *limit
}
