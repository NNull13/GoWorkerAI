package workflows

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Authority returns the digest of the permissions and gates for one workflow
// on one project. It reports false if the workflow cannot run on the project.
func Authority(cat Catalog, project, workflow string) (string, bool) {
	p, ok := cat.Projects[project]
	if !ok {
		return "", false
	}
	w, ok := cat.Workflows[workflow]
	if !ok || !w.AllowsProject(project) {
		return "", false
	}
	// Rails, including the approval timeout, stay out of this digest so that
	// narrowing them never invalidates admitted tasks; see RailsWidened.
	fields := []any{projectAuthority(p), struct {
		Digest string `json:"tools_digest"`
	}{ToolsDigest(cat.Tools)}}
	for _, step := range w.Steps {
		fields = append(fields, step.ID, step.Kind, step.Profile, step.From, step.Of)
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
		if step.Wake != nil {
			// JSON tags define the canonical bytes of a wake budget; changing them changes the workflow authority hash.
			fields = append(fields, struct {
				On       []string `json:"on"`
				Batch    string   `json:"batch"`
				MaxWakes int      `json:"max_wakes"`
			}{slices.Sorted(slices.Values(step.Wake.On)), step.Wake.Batch.String(), step.Wake.MaxWakes})
		}
		if step.Output != nil {
			// JSON tags define the canonical bytes of a step handoff; changing them changes the workflow authority hash.
			type field struct {
				Name     string   `json:"name"`
				Type     string   `json:"type"`
				Required bool     `json:"required,omitempty"`
				MaxBytes int      `json:"max_bytes,omitempty"`
				Enum     []string `json:"enum,omitempty"`
			}
			output := struct {
				Fields   []field `json:"fields"`
				MaxBytes int     `json:"max_bytes"`
			}{Fields: make([]field, 0, len(step.Output.Fields)), MaxBytes: step.Output.Limit()}
			for _, f := range step.Output.Fields {
				output.Fields = append(output.Fields, field{f.Name, string(f.Type), f.Required, f.MaxBytes, f.Enum})
			}
			fields = append(fields, struct {
				Output any `json:"output"`
			}{output})
		}
		if step.Profile != "" {
			profile, ok := cat.Profiles[step.Profile]
			if !ok {
				return "", false
			}
			fields = append(fields, profileAuthority(profile))
		}
		if step.Role != "" {
			role, ok := roleAuthority(cat, step)
			if !ok {
				return "", false
			}
			fields = append(fields, role)
		}
	}
	data, _ := json.Marshal(fields)
	return fmt.Sprintf("%x", sha256.Sum256(data)), true
}

// JSON tags define the canonical bytes of the project check command; changing them changes the workflow authority hash.
type authorityCommand struct {
	Argv    []string `json:"argv,omitempty"`
	Timeout string   `json:"timeout,omitempty"`
	Format  string   `json:"format,omitempty"`
}

func projectAuthority(p Project) any {
	// JSON tags define the canonical bytes of project authority; changing them changes the workflow authority hash.
	value := struct {
		Root  string           `json:"root"`
		Check authorityCommand `json:"check,omitzero"`
	}{Root: p.Root}
	if len(p.Check.Argv) > 0 {
		value.Check = authorityCommand{p.Check.Argv, p.Check.Timeout.String(), p.Check.Format}
	}
	return value
}

func profileAuthority(p Profile) []any {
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
	return fields
}

func roleAuthority(cat Catalog, step Step) (any, bool) {
	// These fields define the canonical bytes of a role step's authority.
	type memberAuthority struct {
		Name      string `json:"name"`
		Profile   string `json:"profile"`
		Authority []any  `json:"authority"`
	}
	var members []memberAuthority
	for name, member := range cat.Team {
		if member.Role != step.Role {
			continue
		}
		profile, ok := cat.Profiles[member.Profile]
		if !ok {
			return nil, false
		}
		members = append(members, memberAuthority{name, member.Profile, profileAuthority(profile)})
	}
	if len(members) == 0 {
		return nil, false
	}
	slices.SortFunc(members, func(a, b memberAuthority) int {
		return strings.Compare(a.Name, b.Name)
	})
	return struct {
		Role          string            `json:"role"`
		CrossProvider bool              `json:"cross_provider"`
		Members       []memberAuthority `json:"members"`
	}{step.Role, step.CrossProvider, members}, true
}

// AuthorityChanges lists new or changed project, profile, workflow, and trigger authority.
func AuthorityChanges(prior, next Catalog) []string {
	changes := make([]string, 0)
	for id, p := range next.Projects {
		old, ok := prior.Projects[id]
		if !ok || old.Root != p.Root || old.Check.Timeout != p.Check.Timeout || old.Check.Format != p.Check.Format || !slices.Equal(old.Check.Argv, p.Check.Argv) {
			changes = append(changes, "project/"+id)
		}
	}
	for id, p := range next.Profiles {
		old, ok := prior.Profiles[id]
		// Compare the same fields the workflow hash uses, so the two never drift apart.
		if !ok || !sameAuthority(profileAuthority(old), profileAuthority(p)) {
			changes = append(changes, "profile/"+id)
		}
	}
	for id, w := range next.Workflows {
		for _, project := range w.Projects {
			before, _ := Authority(prior, project, id)
			after, _ := Authority(next, project, id)
			if before != after {
				changes = append(changes, "workflow/"+id+"/"+project)
			}
		}
	}
	for id, trigger := range next.Triggers {
		if old, ok := prior.Triggers[id]; !ok || trigger.widens(old) {
			changes = append(changes, "trigger/"+id)
		}
	}
	slices.Sort(changes)
	return changes
}

func sameAuthority(a, b []any) bool {
	x, errX := json.Marshal(a)
	y, errY := json.Marshal(b)
	return errX == nil && errY == nil && string(x) == string(y)
}
