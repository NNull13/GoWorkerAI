package workflows

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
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
	// JSON tags define the canonical bytes of the approval timeout; changing them changes the workflow authority hash.
	fields := []any{projectAuthority(p), struct {
		Timeout string `json:"timeout,omitempty"`
	}{cat.ApprovalTimeout.String()}, struct {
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
	}
	data, _ := json.Marshal(fields)
	return fmt.Sprintf("%x", sha256.Sum256(data)), true
}

// JSON tags define the canonical bytes of the project check command; changing them changes the workflow authority hash.
type authorityCommand struct {
	Argv    []string `json:"argv,omitempty"`
	Timeout string   `json:"timeout,omitempty"`
}

func projectAuthority(p Project) any {
	// JSON tags define the canonical bytes of project authority; changing them changes the workflow authority hash.
	value := struct {
		Root  string           `json:"root"`
		Check authorityCommand `json:"check,omitzero"`
	}{Root: p.Root}
	if len(p.Check.Argv) > 0 {
		value.Check = authorityCommand{p.Check.Argv, p.Check.Timeout.String()}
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
	if p.MaxTurns != 0 {
		fields = append(fields, p.MaxTurns)
	}
	if len(p.Skills) > 0 {
		fields = append(fields, p.Skills)
	}
	return fields
}

// AuthorityChanges lists new or changed project, profile, and workflow authority.
func AuthorityChanges(prior, next Catalog) []string {
	changes := make([]string, 0)
	for id, p := range next.Projects {
		old, ok := prior.Projects[id]
		if !ok || old.Root != p.Root || old.Check.Timeout != p.Check.Timeout || !slices.Equal(old.Check.Argv, p.Check.Argv) {
			changes = append(changes, "project/"+id)
		}
	}
	for id, p := range next.Profiles {
		old, ok := prior.Profiles[id]
		if !ok || old.Adapter != p.Adapter || old.Executable != p.Executable || old.Access != p.Access || old.Network != p.Network || old.Isolation != p.Isolation || !slices.Equal(old.Tools, p.Tools) {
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
	slices.Sort(changes)
	return changes
}
