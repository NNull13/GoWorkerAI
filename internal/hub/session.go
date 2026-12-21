package hub

import "strings"

// sessionRef is a provider session tagged with the profile that produced it.
// It is stored as "<profile>:<id>" for a single model and
// "<profile>/<model>:<id>" for multiple models.
type sessionRef struct{ profile, id string }

func (r sessionRef) String() string {
	if r.id == "" {
		return ""
	}
	return r.profile + ":" + r.id
}

func parseSessionRef(s string) sessionRef {
	i := strings.IndexByte(s, ':')
	// Legacy session IDs can contain colons. In a model-qualified ref the
	// slash precedes the delimiter, and a model name can contain colons.
	if i > 0 && strings.Contains(s[:i], "/") {
		i = strings.LastIndexByte(s, ':')
	}
	if i <= 0 || i == len(s)-1 {
		return sessionRef{}
	}
	return sessionRef{profile: s[:i], id: s[i+1:]}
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
