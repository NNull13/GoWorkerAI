package manifest

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

type triggerDTO struct {
	Source     string                  `json:"source" yaml:"source"`
	Project    string                  `json:"project" yaml:"project"`
	Repository string                  `json:"repository,omitempty" yaml:"repository,omitempty"`
	Label      string                  `json:"label,omitempty" yaml:"label,omitempty"`
	Branch     string                  `json:"branch,omitempty" yaml:"branch,omitempty"`
	Mail       *triggers.MailConfig    `json:"mail,omitempty" yaml:"mail,omitempty"`
	Cron       string                  `json:"cron,omitempty" yaml:"cron,omitempty"`
	Timezone   string                  `json:"timezone,omitempty" yaml:"timezone,omitempty"`
	CatchUp    string                  `json:"catch_up,omitempty" yaml:"catch_up,omitempty"`
	Conditions triggers.Conditions     `json:"conditions,omitzero" yaml:"conditions,omitempty"`
	Target     triggerTarget           `json:"target" yaml:"target"`
	Limits     workflows.TriggerLimits `json:"limits,omitzero" yaml:"limits,omitempty"`
	Sample     map[string]any          `json:"sample,omitempty" yaml:"sample,omitempty"`
}

type triggerTarget struct {
	Workflow string            `json:"workflow" yaml:"workflow"`
	Inputs   map[string]string `json:"inputs,omitempty" yaml:"inputs,omitempty"`
}

func (t triggerDTO) normalized() triggerDTO {
	if t.Source == triggers.ScheduleSource {
		t.Cron = strings.Join(strings.Fields(t.Cron), " ")
		if t.Timezone == "" {
			t.Timezone = "UTC"
		}
		if t.CatchUp == "" {
			t.CatchUp = triggers.Skip
		}
	}
	t.Target.Inputs = maps.Clone(t.Target.Inputs)
	t.Sample = maps.Clone(t.Sample)
	t.Conditions.Rules = slices.Clone(t.Conditions.Rules)
	return t
}

// WithTrigger returns a JSON snapshot with a trigger added or replaced. The
// definition is the JSON of one entry of triggers.
func WithTrigger(snapshot []byte, id string, definition json.RawMessage) ([]byte, error) {
	var config map[string]json.RawMessage
	if err := json.Unmarshal(snapshot, &config); err != nil {
		return nil, fmt.Errorf("read the configuration: %w", err)
	}
	all := make(map[string]json.RawMessage)
	if raw, ok := config["triggers"]; ok {
		if err := json.Unmarshal(raw, &all); err != nil {
			return nil, fmt.Errorf("read the triggers: %w", err)
		}
	}
	all[id] = definition
	raw, err := json.Marshal(all)
	if err != nil {
		return nil, newErrors(CodeInvalidValue, "triggers."+id, "the definition is not valid JSON")
	}
	config["triggers"] = raw
	return json.Marshal(config)
}

func (c configDTO) validateTriggers(errs *Errors) {
	checkEntries(errs, "triggers", len(c.Triggers))
	for _, id := range sortedKeys(c.Triggers) {
		t := c.Triggers[id]
		path := joinPath("triggers", id)
		checkID(errs, path, id)
		workflow, ok := c.Workflows[t.Target.Workflow]
		target := workflow.domain(t.Target.Workflow, nil)
		if _, exists := c.Projects[t.Project]; !exists || !ok || !target.AllowsProject(t.Project) {
			errs.add(CodeInvalidValue, path+".target", "target workflow must be allowed on the trigger project")
			continue
		}
		if _, err := t.compile(target); err != nil {
			errs.add(CodeInvalidValue, path, "%v", err)
		}
	}
}

func (t triggerDTO) compile(w workflows.Workflow) (workflows.Trigger, error) {
	result := workflows.Trigger{
		Source: t.Source, Project: t.Project, Workflow: t.Target.Workflow,
		Cron: t.Cron, Timezone: t.Timezone, CatchUp: t.CatchUp, Repository: t.Repository, Label: t.Label, Branch: t.Branch,
		Conditions: t.Conditions, Inputs: maps.Clone(t.Target.Inputs), Limits: t.Limits,
	}
	if t.Limits.MaxPerHour < 0 || t.Limits.MaxPerDay < 0 || t.Limits.MaxOpen < 0 {
		return workflows.Trigger{}, errors.New("limits must be nonnegative")
	}
	if t.Branch != "" && t.Source != triggers.GitSource {
		return result, errors.New("branch is only supported for git triggers")
	}
	if (t.Mail != nil) != (t.Source == triggers.MailSource) {
		return result, errors.New("mail triggers, and only they, take a mail section")
	}
	if err := t.Conditions.Validate(t.Source); err != nil {
		return result, err
	}
	var sample map[string]any
	switch t.Source {
	case triggers.ScheduleSource:
		if t.Repository != "" || t.Label != "" {
			return result, errors.New("repository and label are only supported for github triggers")
		}
		if t.Sample != nil {
			return result, errors.New("sample is only supported for fire triggers")
		}
		if t.Timezone == "" {
			return result, errors.New("timezone is required")
		}
		schedule, err := triggers.ParseSchedule(t.Cron, t.Timezone, t.CatchUp)
		if err != nil {
			return result, err
		}
		result.Schedule = schedule
		item, err := schedule.Item(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339))
		if err != nil {
			return result, err
		}
		sample = item.Fields
	case triggers.GitHubSource:
		if t.Cron != "" || t.Timezone != "" || t.CatchUp != "" || t.Sample != nil {
			return result, errors.New("cron, timezone, catch_up, and sample are not supported for github triggers")
		}
		source, err := triggers.NewGitHub(t.Repository, t.Label, nil)
		if err != nil {
			return result, err
		}
		result.GitHub = source
		sample = source.Fields()
	case triggers.GitSource:
		if t.Cron != "" || t.Timezone != "" || t.CatchUp != "" || t.Sample != nil || t.Repository != "" || t.Label != "" {
			return result, errors.New("git triggers take only a branch")
		}
		if !validBranch(t.Branch) {
			return result, errors.New("branch must name a local branch of the project")
		}
		result.Git = triggers.NewGit(t.Project, t.Branch).WithConditions(t.Conditions)
		sample = result.Git.Fields()
	case triggers.MailSource:
		if t.Cron != "" || t.Timezone != "" || t.CatchUp != "" || t.Sample != nil || t.Repository != "" || t.Label != "" {
			return result, errors.New("mail triggers take only a mail section")
		}
		source, err := triggers.NewMail(*t.Mail)
		if err != nil {
			return result, fmt.Errorf("mail: %w", err)
		}
		result.Mail, result.MailConfig = source, *t.Mail
		sample = source.Fields()
	case triggers.FireSource:
		if t.Repository != "" || t.Label != "" {
			return result, errors.New("repository and label are only supported for github triggers")
		}
		if t.Cron != "" || t.Timezone != "" || t.CatchUp != "" {
			return result, errors.New("cron, timezone, and catch_up are only supported for schedule triggers")
		}
		data, err := json.Marshal(t.Sample)
		if err != nil {
			return result, err
		}
		if t.Sample == nil {
			data = nil
		}
		sample, err = triggers.FireFields("sample", data)
		if err != nil {
			return result, fmt.Errorf("sample: %w", err)
		}
	default:
		return result, errors.New("source must be schedule, git, github, mail, or fire")
	}
	fields := make(map[string]triggers.Field, len(w.Inputs))
	for _, in := range w.Inputs {
		fields[in.Name] = triggers.Field{Type: string(in.Type), MaxBytes: in.MaxBytes}
	}
	for _, name := range sortedKeys(t.Target.Inputs) {
		if len(t.Target.Inputs[name]) > MaxInputBytes {
			return result, fmt.Errorf("template for input %q exceeds %d bytes", name, MaxInputBytes)
		}
	}
	mapping, err := triggers.Compile(t.Target.Inputs, fields)
	if err != nil {
		return result, err
	}
	result.Mapping = mapping
	inputs, err := mapping.Render(sample)
	if err != nil {
		return result, err
	}
	if _, err := w.ValidateInputs(inputs); err != nil {
		return result, err
	}
	return result, nil
}
