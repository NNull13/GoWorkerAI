package manifest

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const (
	// MaxTeamRoleChars bounds TeamMember.Role in Unicode characters.
	MaxTeamRoleChars = 64
	// MaxTeamDescriptionChars bounds TeamMember.Description in Unicode characters.
	MaxTeamDescriptionChars = 200
)

var teamNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

func (c configDTO) validateTeam(errs *Errors) {
	checkEntries(errs, "team", len(c.Team))
	for _, name := range sortedKeys(c.Team) {
		path := joinPath("team", name)
		if !teamNamePattern.MatchString(name) {
			errs.add(CodeInvalidID, path, "team member name %q must match %s", name, teamNamePattern)
		}
		member := c.Team[name]
		profilePath := joinPath(path, "profile")
		switch {
		case member.Profile == "":
			errs.add(CodeRequired, profilePath, "profile is required")
		case !hasKey(c.Profiles, member.Profile):
			errs.add(CodeUnknownProfile, profilePath, "unknown profile %q", member.Profile)
		}
		checkTeamText(errs, joinPath(path, "role"), member.Role, MaxTeamRoleChars)
		checkTeamText(errs, joinPath(path, "description"), member.Description, MaxTeamDescriptionChars)
		if limit := member.MaxParallel; limit != nil && (*limit < 1 || *limit > 8) {
			errs.add(CodeInvalidValue, joinPath(path, "max_parallel"), "max_parallel must be from 1 to 8")
		}
	}
}

type stepCandidate struct {
	member  string
	profile string
}

func (c configDTO) stepCandidates(s Step) []stepCandidate {
	if s.Role == "" {
		return []stepCandidate{{profile: s.Profile}}
	}
	var candidates []stepCandidate
	for _, name := range sortedKeys(c.Team) {
		if member := c.Team[name]; member.Role == s.Role {
			candidates = append(candidates, stepCandidate{member: name, profile: member.Profile})
		}
	}
	return candidates
}

func hasKey[M ~map[K]V, K comparable, V any](m M, key K) bool {
	_, ok := m[key]
	return ok
}

func checkTeamText(errs *Errors, path, value string, maxChars int) {
	if value == "" {
		errs.add(CodeRequired, path, "value is required")
		return
	}
	if !utf8.ValidString(value) {
		errs.add(CodeInvalidValue, path, "text must be valid UTF-8")
		return
	}
	if strings.IndexFunc(value, unicode.IsControl) >= 0 {
		errs.add(CodeInvalidValue, path, "text must be a single line without control characters")
		return
	}
	if strings.TrimSpace(value) == "" {
		errs.add(CodeRequired, path, "value must not be blank")
		return
	}
	if n := utf8.RuneCountInString(value); n > maxChars {
		errs.add(CodeTooLarge, path, "%d characters exceeds the limit of %d", n, maxChars)
	}
}

// checkDescription checks an optional line that says what something is for.
func checkDescription(errs *Errors, path, value string, maxChars int) {
	if value != "" {
		checkTeamText(errs, path, value, maxChars)
	}
}

// launchWarnings says that nobody on the team can launch tasks. Without a member
// that holds a configured task.submit grant, a goal needs a person to choose
// its workflow.
func launchWarnings(c workflows.Catalog) []string {
	if len(c.Workflows) == 0 || len(c.Team) == 0 {
		return nil
	}
	for _, member := range c.Team {
		if _, ok := c.SubmitGrant(member.Profile); ok {
			return nil
		}
	}
	return []string{"nobody on the team can launch tasks, so goals go straight to a workflow: to change it, grant task.submit with workflows to the profile of a member"}
}

// memberSizingWarnings reports dispatch limits below the places of the team
// members that run role steps. A task waiting for a member keeps its dispatch
// slot and project reservation, so such limits can leave members idle.
func memberSizingWarnings(c workflows.Catalog) []string {
	if len(c.Projects) == 0 {
		return nil
	}
	places := func(projects ...string) int {
		roles := make(map[string]bool)
		for _, w := range c.Workflows {
			if len(projects) > 0 && !w.AllowsProject(projects[0]) {
				continue
			}
			for _, step := range w.AllSteps() {
				if step.Kind == workflows.StepAgent && step.Role != "" {
					roles[step.Role] = true
				}
			}
		}
		total := 0
		for _, member := range c.Team {
			if roles[member.Role] {
				total += max(1, member.MaxParallel)
			}
		}
		return total
	}
	var warnings []string
	if total := places(); max(1, c.MaxSlots) < total {
		warnings = append(warnings, fmt.Sprintf("the team can work on %d tasks at once, but max_slots is %d: set max_slots to %d or some members can stay idle", total, max(1, c.MaxSlots), total))
	}
	for _, id := range sortedKeys(c.Projects) {
		limit := max(1, c.Projects[id].MaxParallel)
		if total := places(id); limit < total {
			warnings = append(warnings, fmt.Sprintf("the team can work on %d tasks of project %s at once, but its max_parallel is %d: set it to %d or some members can stay idle", total, id, limit, total))
		}
	}
	return warnings
}
