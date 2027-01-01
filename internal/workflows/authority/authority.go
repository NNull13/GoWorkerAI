// Package authority says what the workflows of a configuration may do, so that a change of
// it asks for a confirmation and stops the tasks that lost it.
package authority

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Of returns the digest of the permissions and gates for one workflow
// on one project. It reports false if the workflow cannot run on the project.
func Of(cat workflows.Catalog, project, workflow string) (string, bool) {
	p, ok := cat.Projects[project]
	if !ok {
		return "", false
	}
	w, ok := cat.FindWorkflow(workflow)
	if !ok || !w.AllowsProject(project) {
		return "", false
	}
	// Rails, including the approval timeout, stay out of this digest so that
	// narrowing them never invalidates admitted tasks; see RailsWidened.
	members := membersIn(cat)
	fields := []any{projectAuthority(p), struct {
		Digest string `json:"tools_digest"`
	}{workflows.ToolsDigest(grantedTools(cat, stepProfiles(cat, w.Steps, members), stepTools(w.Steps...)))}}
	if w.StartsFrom != "" {
		fields = append(fields, "starts_from", w.StartsFrom)
	}
	for _, step := range w.Steps {
		authority, ok := stepAuthority(cat, step, members)
		if !ok {
			return "", false
		}
		fields = append(fields, authority...)
	}
	data, _ := json.Marshal(fields)
	return fmt.Sprintf("%x", sha256.Sum256(data)), true
}

// SameStep reports whether one step of a workflow runs on project
// with the same authority in next as in prior: the project root, the check
// command for a check step, the step itself, the profiles it runs as, and the
// tools they are granted. A role step compares
// the members prior gives the role, so members added in next, which a task
// pinned to prior never runs as, leave it unchanged. Rails stay out, as in
// Authority.
func SameStep(prior, next workflows.Catalog, project, workflow, step string) bool {
	members := membersIn(prior)
	before, ok := stepDigest(prior, project, workflow, step, members)
	if !ok {
		return false
	}
	after, ok := stepDigest(next, project, workflow, step, members)
	return ok && after == before
}

// stepDigest returns the canonical bytes of one step's authority in cat, with
// role steps limited to members.
func stepDigest(cat workflows.Catalog, project, workflow, id string, members rolesOf) (string, bool) {
	p, ok := cat.Projects[project]
	if !ok {
		return "", false
	}
	w, ok := cat.FindWorkflow(workflow)
	if !ok || !w.AllowsProject(project) {
		return "", false
	}
	i := slices.IndexFunc(w.Steps, func(s workflows.Step) bool { return s.ID == id })
	if i < 0 {
		return "", false
	}
	step := w.Steps[i]
	authority, ok := stepAuthority(cat, step, members)
	if !ok {
		return "", false
	}
	profiles := stepProfiles(cat, []workflows.Step{step}, members)
	if step.Kind != workflows.StepCheck {
		// Only check steps run the project check command.
		p = workflows.Project{Root: p.Root}
	}
	// The workspace already exists when a step runs.
	p.BaseBranch = ""
	data, _ := json.Marshal(append([]any{projectAuthority(p), grantedTools(cat, profiles, stepTools(step))}, authority...))
	return string(data), true
}

// rolesOf returns the names of the members that a role has.
type rolesOf func(role string) []string

func membersIn(cat workflows.Catalog) rolesOf {
	return func(role string) []string { return roleMembers(cat, role) }
}

// stepProfiles names every profile that the steps can run as.
func stepProfiles(cat workflows.Catalog, steps []workflows.Step, members rolesOf) []string {
	var profiles []string
	for _, step := range steps {
		if step.Role == "" {
			profiles = append(profiles, step.Profile)
			continue
		}
		for _, name := range members(step.Role) {
			profiles = append(profiles, cat.Team[name].Profile)
		}
	}
	return profiles
}

// stepTools names the tools that the steps use on their own.
func stepTools(steps ...workflows.Step) []string {
	var names []string
	for _, step := range steps {
		if step.Tool != "" {
			names = append(names, step.Tool)
		}
	}
	return names
}

// grantedTools returns the tool definitions that any of profiles is granted or
// that is in own, in catalog order. A grant names a tool or one tool an MCP server exposes.
func grantedTools(cat workflows.Catalog, profiles, own []string) []workflows.Tool {
	var granted []workflows.Tool
	for _, tool := range cat.Tools {
		if slices.Contains(own, tool.Name) || slices.ContainsFunc(profiles, func(name string) bool {
			return slices.ContainsFunc(cat.Profiles[name].Tools, func(grant string) bool {
				return grant == tool.Name || strings.HasPrefix(grant, tool.Name+".")
			})
		}) {
			granted = append(granted, tool)
		}
	}
	return granted
}

// stepAuthority returns the canonical fields of one step: its own settings and
// the profile or role members it runs as. A parallel step has those of all the
// steps in its branches. Their labels stay out.
func stepAuthority(cat workflows.Catalog, step workflows.Step, members rolesOf) ([]any, bool) {
	fields := []any{step.ID, step.Kind, step.Profile, step.From, step.Of}
	if step.In != (workflows.Branch{}) {
		// JSON tags define the canonical bytes of the place of a step; changing them changes the workflow authority hash.
		fields = append(fields, struct {
			Decision string `json:"in_decision"`
			Path     string `json:"in_path"`
		}{step.In.Decision, step.In.Path})
	}
	if step.Decision != nil {
		fields = append(fields, step.Decision.Canonical())
	}
	for _, branch := range step.Parallel {
		fields = append(fields, branch.Name, grantedTools(cat, stepProfiles(cat, branch.Steps, members), stepTools(branch.Steps...)))
		for _, child := range branch.Steps {
			authority, ok := stepAuthority(cat, child, members)
			if !ok {
				return nil, false
			}
			fields = append(fields, authority)
		}
	}
	switch {
	case step.Send == nil:
	case step.Kind != workflows.StepParallel:
		fields = append(fields, step.Send.Canonical(), step.With)
	case step.Send.Canonical().OnFailure != "":
		// JSON tags define the canonical bytes of a parallel step; changing them changes the workflow authority hash.
		fields = append(fields, struct {
			OnFailure string `json:"on_failure"`
		}{step.Send.OnFailure})
	}
	if step.Tool != "" {
		// JSON tags define the canonical bytes of a tool step; changing them changes the workflow authority hash.
		fields = append(fields, struct {
			Tool string                     `json:"tool"`
			With map[string]workflows.Value `json:"with,omitempty"`
			GoOn bool                       `json:"go_on,omitempty"`
		}{step.Tool, step.With, step.GoOn})
	}
	if step.Kind == workflows.StepAction {
		fields = append(fields, step.CanonicalAsk())
	}
	if step.MaxFixAttempts != 0 {
		fields = append(fields, struct {
			MaxFixAttempts int `json:"max_fix_attempts,omitempty"`
		}{step.MaxFixAttempts})
	}
	if step.MaxRevisions != 0 {
		fields = append(fields, struct {
			MaxRevisions int `json:"max_revisions,omitempty"`
		}{step.MaxRevisions})
	}
	if step.AllowEmpty {
		fields = append(fields, struct {
			AllowEmpty bool `json:"allow_empty"`
		}{true})
	}
	if step.Revise != "" {
		fields = append(fields, struct {
			Revise string `json:"revise,omitempty"`
		}{step.Revise})
	}
	if step.Judge != "" {
		// The approval policy stays out, like the rails it replaces.
		fields = append(fields, struct {
			Judge string `json:"judge,omitempty"`
		}{step.Judge})
	}
	if step.Wake != nil {
		// JSON tags define the canonical bytes of a wake budget; changing them changes the workflow authority hash.
		fields = append(fields, struct {
			On       []string `json:"on"`
			Batch    string   `json:"batch"`
			MaxWakes int      `json:"max_wakes"`
		}{slices.Sorted(slices.Values(step.Wake.On)), step.Wake.Batch.String(), step.Wake.MaxWakes})
	}
	if step.Rework != nil {
		// JSON tags define the canonical bytes of a rework loop; changing them changes the workflow authority hash.
		fields = append(fields, struct {
			Step      string `json:"step"`
			Field     string `json:"field"`
			Equals    string `json:"equals"`
			MaxRounds int    `json:"max_rounds"`
		}{step.Rework.Step, step.Rework.Field, step.Rework.Equals, step.Rework.MaxRounds})
	}
	if step.Output != nil {
		// JSON tags define the canonical bytes of a step handoff; changing them changes the workflow authority hash.
		type field struct {
			Name     string   `json:"name"`
			Type     string   `json:"type"`
			Required bool     `json:"required,omitempty"`
			MaxBytes int      `json:"max_bytes,omitempty"`
			Enum     []string `json:"enum,omitempty"`
			MaxItems int      `json:"max_items,omitempty"`
			Fields   []field  `json:"fields,omitempty"`
		}
		output := struct {
			Fields   []field `json:"fields"`
			MaxBytes int     `json:"max_bytes"`
		}{Fields: make([]field, 0, len(step.Output.Fields)), MaxBytes: step.Output.Limit()}
		var canonical func(workflows.Input) field
		canonical = func(f workflows.Input) field {
			out := field{f.Name, string(f.Type), f.Required, f.MaxBytes, f.Enum, f.MaxItems, nil}
			for _, nested := range f.Fields {
				out.Fields = append(out.Fields, canonical(nested))
			}
			return out
		}
		for _, f := range step.Output.Fields {
			output.Fields = append(output.Fields, canonical(f))
		}
		fields = append(fields, struct {
			Output any `json:"output"`
		}{output})
	}
	if step.Profile != "" {
		profile, ok := cat.Profiles[step.Profile]
		if !ok {
			return nil, false
		}
		fields = append(fields, profileAuthority(profile))
	}
	if step.Role != "" {
		role, ok := roleAuthority(cat, step, members(step.Role))
		if !ok {
			return nil, false
		}
		fields = append(fields, role)
	}
	return fields, true
}

// JSON tags define the canonical bytes of the project commands; changing them changes the workflow authority hash.
type command struct {
	Argv    []string `json:"argv,omitempty"`
	Timeout string   `json:"timeout,omitempty"`
	Format  string   `json:"format,omitempty"`
	// MaxParallel stays out of the bytes at its default of one, so projects that never set it keep their hash.
	MaxParallel int `json:"max_parallel,omitempty"`
}

func projectAuthority(p workflows.Project) any {
	// JSON tags define the canonical bytes of project authority; changing them changes the workflow authority hash.
	value := struct {
		Root       string  `json:"root"`
		BaseBranch string  `json:"base_branch,omitempty"`
		Setup      command `json:"setup,omitzero"`
		Check      command `json:"check,omitzero"`
		Lint       command `json:"lint,omitzero"`
	}{Root: p.Root, BaseBranch: p.BaseBranch}
	if len(p.Setup.Argv) > 0 {
		value.Setup = command{Argv: p.Setup.Argv, Timeout: p.Setup.Timeout.String()}
	}
	if len(p.Check.Argv) > 0 {
		value.Check = command{Argv: p.Check.Argv, Timeout: p.Check.Timeout.String(), Format: p.Check.Format}
		if p.Check.MaxParallel > 1 {
			value.Check.MaxParallel = p.Check.MaxParallel
		}
	}
	if len(p.Lint.Argv) > 0 {
		value.Lint = command{Argv: p.Lint.Argv, Timeout: p.Lint.Timeout.String()}
	}
	return value
}

func profileAuthority(p workflows.Profile) []any {
	// JSON tags define the canonical bytes of the access policy; changing them changes the workflow authority hash.
	policy := struct {
		Access  string `json:"access"`
		Network bool   `json:"network"`
	}{p.Access, p.Network}
	fields := []any{p.Adapter, p.Executable, policy, p.Isolation, p.Tools}
	if p.MaxTurns != 0 || p.MaxOutputBytes != 0 || p.MaxContinues != 0 {
		// JSON tags define the canonical bytes of the limits; changing them changes the workflow authority hash.
		fields = append(fields, struct {
			MaxTurns       int `json:"max_turns,omitempty"`
			MaxOutputBytes int `json:"max_output_bytes,omitempty"`
			MaxContinues   int `json:"max_continues,omitempty"`
		}{p.MaxTurns, p.MaxOutputBytes, p.MaxContinues})
	}
	if len(p.Skills) > 0 {
		fields = append(fields, p.Skills)
	}
	if len(p.Alternates) > 0 {
		// JSON tags define the canonical bytes of the alternates; changing them changes the workflow authority hash.
		type alternate struct {
			Adapter    string `json:"adapter"`
			Executable string `json:"executable,omitempty"`
		}
		alternates := make([]alternate, 0, len(p.Alternates))
		for _, choice := range p.Alternates {
			alternates = append(alternates, alternate{choice.Adapter, choice.Executable})
		}
		fields = append(fields, struct {
			Alternates []alternate `json:"alternates"`
		}{alternates})
	}
	return fields
}

// roleMembers returns the names of the members of role, sorted.
func roleMembers(cat workflows.Catalog, role string) []string {
	if role == "" {
		return nil
	}
	var names []string
	for name, member := range cat.Team {
		if member.Role == role {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// roleAuthority returns the authority of a role step run as members, given in
// name order. Each member must hold the step's role in cat.
func roleAuthority(cat workflows.Catalog, step workflows.Step, members []string) (any, bool) {
	// These fields define the canonical bytes of a role step's authority.
	type memberAuthority struct {
		Name      string `json:"name"`
		Profile   string `json:"profile"`
		Authority []any  `json:"authority"`
	}
	if len(members) == 0 {
		return nil, false
	}
	authorities := make([]memberAuthority, 0, len(members))
	for _, name := range members {
		member, ok := cat.Team[name]
		if !ok || member.Role != step.Role {
			return nil, false
		}
		profile, ok := cat.Profiles[member.Profile]
		if !ok {
			return nil, false
		}
		authorities = append(authorities, memberAuthority{name, member.Profile, profileAuthority(profile)})
	}
	return struct {
		Role          string            `json:"role"`
		CrossProvider bool              `json:"cross_provider"`
		Members       []memberAuthority `json:"members"`
	}{step.Role, step.CrossProvider, authorities}, true
}

// Changes lists new or changed project, profile, workflow, trigger, and webhook authority.
func Changes(prior, next workflows.Catalog) []string {
	changes := make([]string, 0)
	for id, p := range next.Projects {
		old, ok := prior.Projects[id]
		if !ok || old.Root != p.Root || old.BaseBranch != p.BaseBranch || old.Check.Timeout != p.Check.Timeout || old.Check.Format != p.Check.Format || max(1, old.Check.MaxParallel) != max(1, p.Check.MaxParallel) || !slices.Equal(old.Check.Argv, p.Check.Argv) ||
			old.Setup.Timeout != p.Setup.Timeout || !slices.Equal(old.Setup.Argv, p.Setup.Argv) || old.Lint.Timeout != p.Lint.Timeout || !slices.Equal(old.Lint.Argv, p.Lint.Argv) {
			changes = append(changes, "project/"+id)
		}
	}
	for id, p := range next.Profiles {
		old, ok := prior.Profiles[id]
		// Compare the same fields the workflow hash uses, so the two never drift apart.
		if !ok || !same(profileAuthority(old), profileAuthority(p)) {
			changes = append(changes, "profile/"+id)
		}
	}
	for id, w := range next.Workflows {
		for _, project := range w.Projects {
			before, _ := Of(prior, project, id)
			after, _ := Of(next, project, id)
			if before != after {
				changes = append(changes, "workflow/"+id+"/"+project)
			}
		}
	}
	for id, trigger := range next.Triggers {
		if old, ok := prior.Triggers[id]; !ok || trigger.Widens(old) {
			changes = append(changes, "trigger/"+id)
		}
	}
	if next.Webhooks.Widens(prior.Webhooks) {
		changes = append(changes, "webhooks/"+next.Webhooks.Reach)
	}
	slices.Sort(changes)
	return changes
}

func same(a, b []any) bool {
	x, errX := json.Marshal(a)
	y, errY := json.Marshal(b)
	return errX == nil && errY == nil && string(x) == string(y)
}
