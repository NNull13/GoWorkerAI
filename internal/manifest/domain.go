package manifest

import (
	"encoding/base64"
	"fmt"
	"maps"
	"strings"
	"time"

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
		p := c.Projects[id]
		check, err := p.Check.domain(joinPath(joinPath("projects", id), "check"))
		if err != nil {
			return workflows.Catalog{}, err
		}
		var lint workflows.Command
		if p.Check.Lint != nil {
			if lint, err = p.Check.Lint.domain(joinPath(joinPath("projects", id), "check.lint")); err != nil {
				return workflows.Catalog{}, err
			}
		}
		rails, err := p.Rails.catalog(joinPath(joinPath("projects", id), "rails"))
		if err != nil {
			return workflows.Catalog{}, err
		}
		cat.Projects[id] = workflows.Project{ID: id, Root: p.Root, BaseBranch: p.BaseBranch, Check: check, Lint: lint, MaxParallel: dispatchLimit(p.MaxParallel), Rails: rails}
	}

	for _, id := range sortedKeys(c.Profiles) {
		p := c.Profiles[id]
		timeout, err := parseDuration(joinPath(joinPath("profiles", id), "timeout"), p.Timeout, DefaultProfileTimeout)
		if err != nil {
			return workflows.Catalog{}, err
		}
		var resolved []skills.Skill
		for _, name := range p.Skills {
			source := c.Skills[name]
			value := skills.Skill{Name: name, Description: source.Description}
			for _, f := range source.Files {
				data, err := base64.StdEncoding.DecodeString(f.Data)
				if err != nil {
					return workflows.Catalog{}, err
				}
				value.Files = append(value.Files, skills.File{Path: f.Path, Data: data})
			}
			resolved = append(resolved, value)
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
		cat.Profiles[id] = workflows.Profile{
			Skills:        resolved,
			ID:            id,
			Tools:         cloneStrings(p.Tools),
			Adapter:       p.Adapter,
			Model:         model,
			Models:        models,
			ModelStrategy: strategy,
			Instructions:  p.Instructions,
			Timeout:       timeout,
			Isolation:     p.Isolation,
			Access:        p.Access,
			Network:       p.Network,
			Executable:    c.Executables[p.Adapter],
		}
		if p.MaxContinues != nil {
			profile := cat.Profiles[id]
			profile.MaxContinues = *p.MaxContinues
			cat.Profiles[id] = profile
		}
		if p.MaxTurns != nil {
			profile := cat.Profiles[id]
			profile.MaxTurns = *p.MaxTurns
			cat.Profiles[id] = profile
		}
		if p.MaxOutputBytes != nil {
			profile := cat.Profiles[id]
			profile.MaxOutputBytes = *p.MaxOutputBytes
			cat.Profiles[id] = profile
		}
	}

	for _, id := range sortedKeys(c.Workflows) {
		w := c.Workflows[id].domain(id, cat.Profiles)
		if w.Rails, err = c.Workflows[id].Rails.catalog(joinPath(joinPath("workflows", id), "rails")); err != nil {
			return workflows.Catalog{}, err
		}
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
		FreshSession: w.FreshSession,
		Projects:     cloneStrings(w.Projects),
		Inputs:       make([]workflows.Input, 0, len(w.Inputs)),
		Steps:        make([]workflows.Step, 0, len(w.Steps)),
	}
	for _, name := range sortedKeys(w.Inputs) {
		in := w.Inputs[name]
		out.Inputs = append(out.Inputs, workflows.Input{
			Name:     name,
			Type:     workflows.InputType(in.Type),
			Required: in.Required,
			MaxBytes: in.MaxBytes,
			Enum:     cloneStrings(in.Enum),
		})
	}
	flat := w.flat("")
	implicitChecks, read := make(map[string]string), make(map[string]bool)
	for _, s := range flat {
		for _, p := range s.Paths {
			for _, rule := range p.Rules {
				if step, _, ok := workflows.CutStepField(rule.Field); ok && !strings.HasPrefix(rule.Field, workflows.InputField) {
					read[step] = true
				}
			}
		}
		if s.hasImplicitCheck() {
			implicitChecks[s.ID] = s.ID + implicitCheckSuffix
		}
	}
	for _, s := range flat {
		step := workflows.Step{
			In:            s.in,
			ID:            s.ID,
			Kind:          workflows.StepKind(s.Type),
			Profile:       s.Profile,
			Role:          s.Role,
			CrossProvider: s.CrossProvider != nil && *s.CrossProvider,
			Check:         s.hasImplicitCheck(),
			Prompt:        s.Prompt,
			From:          cloneStrings(s.From),
		}
		for _, ref := range s.Of {
			step.Of = append(step.Of, ref)
			if checkID, ok := implicitChecks[ref]; ok {
				step.Of = append(step.Of, checkID)
			}
		}
		step.CompletionStatus = s.Type == StepAgent && profiles[s.Profile].MaxContinues > 0
		if s.FreshSession != nil {
			step.FreshSession = *s.FreshSession
		}
		step.AllowEmpty = s.AllowEmpty != nil && *s.AllowEmpty
		if s.Context != nil {
			ctx := workflows.StepContext{Touches: cloneStrings(s.Context.Touches)}
			if s.Context.TouchesInput != nil {
				ctx.TouchesInput = *s.Context.TouchesInput
			}
			if s.Context.Evidence != nil {
				ctx.Evidence = *s.Context.Evidence
			}
			step.Context = &ctx
		}
		if s.Output != nil {
			out := workflows.Output{MaxBytes: s.Output.MaxBytes}
			for _, f := range s.Output.Fields {
				out.Fields = append(out.Fields, workflows.Input{
					Name: f.Name, Type: workflows.InputType(f.Type), Required: f.Required,
					MaxBytes: f.MaxBytes, Enum: cloneStrings(f.Enum),
				})
			}
			step.Output = &out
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
		if s.Type == StepDecision {
			step.Decision = s.decision()
		}
		step.Unsure = read[s.ID]
		out.Steps = append(out.Steps, step)
		if step.Check {
			out.Steps = append(out.Steps, workflows.Step{ID: implicitChecks[s.ID], Kind: workflows.StepCheck, In: s.in})
		}
	}
	return out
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
