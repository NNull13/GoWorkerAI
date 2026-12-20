package manifest

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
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
	}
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
