package hub

import "strings"

// sessionRef is a provider session tagged with the profile that produced it.
// It is stored in tasks.provider_session as "<profile>:<id>"; profile IDs
// never contain ':' (manifest idPattern).
type sessionRef struct{ profile, id string }

func (r sessionRef) String() string {
	if r.id == "" {
		return ""
	}
	return r.profile + ":" + r.id
}

func parseSessionRef(s string) sessionRef {
	profile, id, ok := strings.Cut(s, ":")
	if !ok || profile == "" || id == "" {
		return sessionRef{}
	}
	return sessionRef{profile: profile, id: id}
}

// Revision checkpoints also bind the provider session to the assigned member.
func revisionSessionID(checkpoint, profile, member string) string {
	ref := parseSessionRef(checkpoint)
	assigned, id, ok := strings.Cut(ref.id, ":")
	if !ok || ref.profile != profile || assigned != member {
		return ""
	}
	return id
}
