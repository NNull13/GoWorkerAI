package manifest

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/finished"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/fire"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/git"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/github"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/mail"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/schedule"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/webhook"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

type triggerDTO struct {
	Source     string                  `json:"source" yaml:"source"`
	Project    string                  `json:"project" yaml:"project"`
	Repository string                  `json:"repository,omitempty" yaml:"repository,omitempty"`
	Label      string                  `json:"label,omitempty" yaml:"label,omitempty"`
	Branch     string                  `json:"branch,omitempty" yaml:"branch,omitempty"`
	Drafts     bool                    `json:"drafts,omitempty" yaml:"drafts,omitempty"`
	After      string                  `json:"after,omitempty" yaml:"after,omitempty"`
	Outcome    string                  `json:"outcome,omitempty" yaml:"outcome,omitempty"`
	Mail       *mail.Config            `json:"mail,omitempty" yaml:"mail,omitempty"`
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
			t.CatchUp = schedule.Skip
		}
	}
	if t.Source == triggers.WorkflowSource && t.Outcome == "" {
		t.Outcome = finished.Succeeded
	}
	t.Target.Inputs = maps.Clone(t.Target.Inputs)
	t.Sample = maps.Clone(t.Sample)
	t.Conditions.Rules = slices.Clone(t.Conditions.Rules)
	return t
}

// WithTrigger returns a JSON snapshot with a trigger added or replaced. The
// definition is the JSON of one entry of triggers. A workflow, if any, is the
// JSON of the one that the trigger starts, which is added or replaced too.
func WithTrigger(snapshot []byte, id string, definition, workflow json.RawMessage) ([]byte, error) {
	if len(workflow) > 0 {
		var t triggerDTO
		if err := json.Unmarshal(definition, &t); err != nil {
			return nil, newErrors(CodeInvalidValue, "triggers."+id, "the definition is not a trigger")
		}
		var err error
		if snapshot, err = withEntry(snapshot, "workflows", t.Target.Workflow, workflow); err != nil {
			return nil, err
		}
	}
	return withEntry(snapshot, "triggers", id, definition)
}

// withEntry returns a snapshot with an entry of a section added or replaced.
func withEntry(snapshot []byte, section, id string, definition json.RawMessage) ([]byte, error) {
	var config map[string]json.RawMessage
	if err := json.Unmarshal(snapshot, &config); err != nil {
		return nil, fmt.Errorf("read the configuration: %w", err)
	}
	all := make(map[string]json.RawMessage)
	if raw, ok := config[section]; ok {
		if err := json.Unmarshal(raw, &all); err != nil {
			return nil, fmt.Errorf("read the %s: %w", section, err)
		}
	}
	all[id] = definition
	raw, err := json.Marshal(all)
	if err != nil {
		return nil, newErrors(CodeInvalidValue, section+"."+id, "the definition is not valid JSON")
	}
	config[section] = raw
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
		after := c.Workflows[t.After]
		if _, err := t.compile(target, after.domain(t.After, nil)); err != nil {
			errs.add(CodeInvalidValue, path, "%v", err)
			continue
		}
		if t.Source == triggers.WorkflowSource && c.leadsTo(t.Project, t.Target.Workflow, t.After) {
			errs.add(CodeInvalidValue, path+".after", "workflow %q would start itself without end through its triggers", t.After)
		}
	}
}

// leadsTo reports whether the end of a workflow starts another one, directly or
// through more triggers.
func (c configDTO) leadsTo(project, from, to string) bool {
	reached := map[string]bool{from: true}
	for next := []string{from}; len(next) > 0; next = next[1:] {
		if next[0] == to {
			return true
		}
		for _, t := range c.Triggers {
			if t.Source == triggers.WorkflowSource && t.Project == project && t.After == next[0] && !reached[t.Target.Workflow] {
				reached[t.Target.Workflow] = true
				next = append(next, t.Target.Workflow)
			}
		}
	}
	return false
}

// start is one way in which a task of a workflow on a project starts another.
type start struct {
	from, to [2]string // workflow and project
	by       string
	sends    bool
}

// starts lists what each workflow starts: with its workflow steps, with the
// tools of its agents, and, when it ends, with the triggers that wait for it.
func (c configDTO) starts() []start {
	var all []start
	for _, id := range sortedKeys(c.Workflows) {
		flow := c.Workflows[id]
		for _, project := range flow.Projects {
			from := [2]string{id, project}
			for _, step := range flow.withBranches("") {
				if step.Type == StepWorkflow {
					all = append(all, start{from, [2]string{step.Workflow, cmp.Or(step.Project, project)}, "step " + step.ID, true})
				}
				if step.Type != StepAgent || !slices.ContainsFunc(c.stepCandidates(step.Step), func(candidate stepCandidate) bool {
					return slices.Contains(c.Profiles[candidate.profile].Tools, workflows.TaskSubmitTool)
				}) {
					continue
				}
				for _, tool := range c.Tools {
					if tool.Kind != "hub" || tool.Name != workflows.TaskSubmitTool {
						continue
					}
					for _, target := range tool.Workflows {
						for _, into := range append([]string{project}, tool.Projects...) {
							all = append(all, start{from, [2]string{target, into}, "agent " + step.ID, false})
						}
					}
				}
			}
		}
	}
	for _, id := range sortedKeys(c.Triggers) {
		if t := c.Triggers[id]; t.Source == triggers.WorkflowSource {
			all = append(all, start{[2]string{t.After, t.Project}, [2]string{t.Target.Workflow, t.Project}, "trigger " + id, false})
		}
	}
	return all
}

// validateSendCycles refuses, at publication, workflows that start each other in
// a circle with a workflow step and a trigger. A circle of only steps, or of
// only triggers, has its own check.
func (c configDTO) validateSendCycles(errs *Errors) {
	if !slices.ContainsFunc(slices.Collect(maps.Values(c.Triggers)), func(t triggerDTO) bool { return t.Source == triggers.WorkflowSource }) {
		return
	}
	all := c.starts()
	reported := make(map[[2]string]bool)
	for _, send := range all {
		if !send.sends || reported[send.from] {
			continue
		}
		// The shortest way back from the target of the step to its workflow.
		reached := map[[2]string]bool{send.to: true}
		routes := [][]start{{send}}
		for len(routes) > 0 {
			route := routes[0]
			routes = routes[1:]
			last := route[len(route)-1]
			if last.to == send.from {
				names := []string{send.from[0]}
				for _, hop := range route {
					names = append(names, "("+hop.by+") "+hop.to[0])
					reported[hop.from] = true
				}
				if slices.ContainsFunc(route, func(hop start) bool { return strings.HasPrefix(hop.by, "trigger ") }) {
					errs.add(CodeConflict, joinPath("workflows", send.from[0]), "workflow %q would start itself without end: %s", send.from[0], strings.Join(names, " -> "))
				}
				break
			}
			for _, next := range all {
				if next.from == last.to && !reached[next.to] {
					reached[next.to] = true
					routes = append(routes, append(slices.Clone(route), next))
				}
			}
		}
	}
}

// compile checks a trigger that starts w. A workflow trigger waits for after.
func (t triggerDTO) compile(w, after workflows.Workflow) (workflows.Trigger, error) {
	result := workflows.Trigger{
		Source: t.Source, Project: t.Project, Workflow: t.Target.Workflow,
		Cron: t.Cron, Timezone: t.Timezone, CatchUp: t.CatchUp, Repository: t.Repository, Label: t.Label, Branch: t.Branch, Drafts: t.Drafts, After: t.After, Outcome: t.Outcome,
		Conditions: t.Conditions, Inputs: maps.Clone(t.Target.Inputs), Limits: t.Limits,
	}
	if t.Limits.MaxPerHour < 0 || t.Limits.MaxPerDay < 0 || t.Limits.MaxOpen < 0 {
		return workflows.Trigger{}, errors.New("limits must be nonnegative")
	}
	if t.Branch != "" && t.Source != triggers.GitSource && t.Source != triggers.PullRequestSource {
		return result, errors.New("branch is only supported for git and pull_request triggers")
	}
	if t.Drafts && t.Source != triggers.PullRequestSource {
		return result, errors.New("drafts is only supported for pull_request triggers")
	}
	if (t.After != "" || t.Outcome != "") && t.Source != triggers.WorkflowSource {
		return result, errors.New("after and outcome are only supported for workflow triggers")
	}
	if (t.Mail != nil) != (t.Source == triggers.MailSource) {
		return result, errors.New("mail triggers, and only they, take a mail section")
	}
	if err := t.Conditions.Validate(t.Source); err != nil {
		return result, err
	}
	sample, err := t.compileSource(&result, after)
	if err != nil {
		return result, err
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

// compileSource checks what the source of the trigger needs, adds it to result
// and returns sample fields of its items.
func (t triggerDTO) compileSource(result *workflows.Trigger, after workflows.Workflow) (map[string]any, error) {
	switch t.Source {
	case triggers.ScheduleSource:
		return t.compileSchedule(result)
	case triggers.GitHubSource:
		return t.compileGitHub(result)
	case triggers.PullRequestSource:
		return t.compilePullRequests(result)
	case triggers.GitSource:
		return t.compileGit(result)
	case triggers.MailSource:
		return t.compileMail(result)
	case triggers.WorkflowSource:
		return t.compileFinished(result, after)
	case triggers.WebhookSource:
		return t.compileWebhook(result)
	case triggers.FireSource:
		return t.compileFire()
	default:
		return nil, errors.New("source must be schedule, git, github, pull_request, mail, workflow, webhook, or fire")
	}
}

func (t triggerDTO) compileSchedule(result *workflows.Trigger) (map[string]any, error) {
	if t.Repository != "" || t.Label != "" {
		return nil, errors.New("repository and label are only supported for github triggers")
	}
	if t.Sample != nil {
		return nil, errors.New("sample is only supported for fire and webhook triggers")
	}
	if t.Timezone == "" {
		return nil, errors.New("timezone is required")
	}
	slots, err := schedule.Parse(t.Cron, t.Timezone, t.CatchUp)
	if err != nil {
		return nil, err
	}
	result.Schedule = slots
	item, err := slots.Item(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	return item.Fields, nil
}

func (t triggerDTO) compileGitHub(result *workflows.Trigger) (map[string]any, error) {
	if t.Cron != "" || t.Timezone != "" || t.CatchUp != "" || t.Sample != nil {
		return nil, errors.New("cron, timezone, catch_up, and sample are not supported for github triggers")
	}
	source, err := github.NewIssues(t.Repository, t.Label)
	if err != nil {
		return nil, err
	}
	result.GitHub = source
	return source.Fields(), nil
}

func (t triggerDTO) compilePullRequests(result *workflows.Trigger) (map[string]any, error) {
	if t.Cron != "" || t.Timezone != "" || t.CatchUp != "" || t.Sample != nil || t.Label != "" {
		return nil, errors.New("pull_request triggers take only a repository, a branch, and drafts")
	}
	if !validBranch(t.Branch) {
		return nil, errors.New("branch must name the branch that the pull requests go into")
	}
	source, err := github.NewPulls(t.Repository, t.Branch, t.Drafts)
	if err != nil {
		return nil, err
	}
	result.PullRequests = source
	return source.Fields(), nil
}

func (t triggerDTO) compileGit(result *workflows.Trigger) (map[string]any, error) {
	if t.Cron != "" || t.Timezone != "" || t.CatchUp != "" || t.Sample != nil || t.Repository != "" || t.Label != "" {
		return nil, errors.New("git triggers take only a branch")
	}
	if !validBranch(t.Branch) {
		return nil, errors.New("branch must name a local branch of the project")
	}
	result.Git = git.New(t.Project, t.Branch).WithConditions(t.Conditions)
	return result.Git.Fields(), nil
}

func (t triggerDTO) compileMail(result *workflows.Trigger) (map[string]any, error) {
	if t.Cron != "" || t.Timezone != "" || t.CatchUp != "" || t.Sample != nil || t.Repository != "" || t.Label != "" {
		return nil, errors.New("mail triggers take only a mail section")
	}
	source, err := mail.New(*t.Mail)
	if err != nil {
		return nil, fmt.Errorf("mail: %w", err)
	}
	result.Mail, result.MailConfig = source, *t.Mail
	return source.Fields(), nil
}

func (t triggerDTO) compileFinished(result *workflows.Trigger, after workflows.Workflow) (map[string]any, error) {
	if t.Cron != "" || t.Timezone != "" || t.CatchUp != "" || t.Sample != nil || t.Repository != "" || t.Label != "" {
		return nil, errors.New("workflow triggers take only after and outcome")
	}
	if !after.AllowsProject(t.Project) {
		return nil, errors.New("after must name a workflow that is allowed on the trigger project")
	}
	if t.Outcome != finished.Succeeded && t.Outcome != finished.Failed && t.Outcome != finished.Any {
		return nil, errors.New("outcome must be succeeded, failed, or any")
	}
	result.Finished = finished.New(t.Project, t.After, t.Outcome, sampleInputs(after))
	return result.Finished.Fields(), nil
}

func (t triggerDTO) compileWebhook(result *workflows.Trigger) (map[string]any, error) {
	if t.Cron != "" || t.Timezone != "" || t.CatchUp != "" || t.Repository != "" || t.Label != "" {
		return nil, errors.New("webhook triggers take only a sample")
	}
	if t.Limits.MaxPerHour == 0 && t.Limits.MaxPerDay == 0 {
		return nil, errors.New("webhook triggers need limits.max_per_hour or limits.max_per_day, so whoever gets the key cannot spend without end")
	}
	item, err := webhook.Sample(t.Sample)
	if err != nil {
		return nil, fmt.Errorf("sample: %w", err)
	}
	result.Sample = &item
	return item.Fields, nil
}

func (t triggerDTO) compileFire() (map[string]any, error) {
	if t.Repository != "" || t.Label != "" {
		return nil, errors.New("repository and label are only supported for github triggers")
	}
	if t.Cron != "" || t.Timezone != "" || t.CatchUp != "" {
		return nil, errors.New("cron, timezone, and catch_up are only supported for schedule triggers")
	}
	data, err := json.Marshal(t.Sample)
	if err != nil {
		return nil, err
	}
	if t.Sample == nil {
		data = nil
	}
	sample, err := fire.Fields("sample", data)
	if err != nil {
		return nil, fmt.Errorf("sample: %w", err)
	}
	return sample, nil
}

// sampleInputs returns a value that each input of a workflow accepts.
func sampleInputs(w workflows.Workflow) map[string]any {
	sample := make(map[string]any, len(w.Inputs))
	for _, in := range w.Inputs {
		switch {
		case len(in.Enum) > 0:
			sample[in.Name] = in.Enum[0]
		case in.Type == workflows.InputInteger:
			sample[in.Name] = 1
		case in.Type == workflows.InputDecimal:
			sample[in.Name] = "1.5"
		case in.Type == workflows.InputBoolean:
			sample[in.Name] = true
		default:
			sample[in.Name] = "Example"
		}
	}
	return sample
}

// minWebhookPort is the first port that a user can open without privileges.
const minWebhookPort = 1024

// Webhooks opens a port for the webhook triggers. Without it nothing listens.
type Webhooks struct {
	Reach     string `json:"reach" yaml:"reach"`
	Port      int    `json:"port,omitempty" yaml:"port,omitempty"`
	PublicURL string `json:"public_url,omitempty" yaml:"public_url,omitempty"`
}

// normalized returns a copy with the default port and the address without a
// final slash.
func (w *Webhooks) normalized() *Webhooks {
	if w == nil {
		return nil
	}
	n := *w
	if n.Port == 0 {
		n.Port = workflows.DefaultWebhookPort
	}
	n.PublicURL = strings.TrimSuffix(strings.TrimSpace(n.PublicURL), "/")
	return &n
}

func (w *Webhooks) validate(errs *Errors) {
	if w == nil {
		return
	}
	switch w.Reach {
	case workflows.ReachComputer, workflows.ReachNetwork, workflows.ReachOutside:
	default:
		errs.add(CodeInvalidValue, "webhooks.reach", "reach must be computer, network, or outside")
	}
	if w.Port < minWebhookPort || w.Port > 65535 {
		errs.add(CodeInvalidValue, "webhooks.port", "port must be %d to 65535", minWebhookPort)
	}
	outside := w.Reach == workflows.ReachOutside
	switch {
	case !outside && w.PublicURL != "":
		errs.add(CodeInvalidValue, "webhooks.public_url", "public_url is only supported with reach outside")
	case outside && !publicAddress(w.PublicURL):
		errs.add(CodeInvalidValue, "webhooks.public_url", "public_url must be the https address of your tunnel, such as https://name.example.com")
	}
}

// publicAddress reports whether text is an https address with only a host.
func publicAddress(text string) bool {
	address, err := url.Parse(text)
	return err == nil && address.Scheme == "https" && address.Hostname() != "" && text == "https://"+address.Host
}

func (w *Webhooks) domain() workflows.Webhooks {
	if w == nil {
		return workflows.Webhooks{}
	}
	return workflows.Webhooks{Reach: w.Reach, Port: w.Port, PublicURL: w.PublicURL}
}
