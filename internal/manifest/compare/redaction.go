package compare

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// NotShown stands for a secret in the values of a Change.
const NotShown = "(not shown)"

// redaction takes the secrets out of values. The manifest refers to secrets by
// name, but a person can paste one in a command, an address or a prompt.
type redaction struct {
	holdsSecret func(string) bool
	hid         bool
}

const secretWord = `(?:token|secret|password|passwd|passphrase|credential|(?:api|access|secret|private|auth|signing)[_-]?key)`

var (
	// reference is the name of a secret or of a variable, which is no secret.
	reference  = regexp.MustCompile(`^(?:env:[A-Za-z_][A-Za-z0-9_]*|secret:[a-z0-9_.-]{1,64})$`)
	secretName = regexp.MustCompile(`(?i)` + secretWord + `$`)
	// secretFlag is an argument whose value is the next one.
	secretFlag = regexp.MustCompile(`(?i)^--?[\w-]*` + secretWord + `$`)
	// inlineSecrets match a secret in the middle of a text. Their groups stay.
	inlineSecrets = []*regexp.Regexp{
		regexp.MustCompile(`(?i)([\w-]*` + secretWord + `["']?\s*[=:]\s*)(?:"[^"]*"|'[^']*'|[^\s"'&]+)`),
		regexp.MustCompile(`(?i)(--?[\w-]*` + secretWord + `\s+)(?:"[^"]*"|'[^']*'|[^\s"']+)`),
		regexp.MustCompile(`(?i)(\b(?:bearer|basic)\s+)[\w.~+/=-]{6,}`),
		regexp.MustCompile(`(?i)(\b[a-z][a-z0-9+.-]*://[^\s?"']*\?)[^\s"']+`),
		regexp.MustCompile(`(?i)(\b[a-z][a-z0-9+.-]*://)[^\s/@"']+(@)`),
	}
)

// value returns a copy of v, the value of key, without its secrets.
func (r *redaction) value(key string, v any) any {
	switch v := v.(type) {
	case string:
		return r.text(key, v)
	case json.Number:
		if secretName.MatchString(key) {
			r.hid = true
			return NotShown
		}
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			previous := ""
			if i > 0 {
				previous, _ = v[i-1].(string)
			}
			if text, ok := item.(string); ok && secretFlag.MatchString(previous) && !strings.HasPrefix(text, "-") {
				r.hid = true
				out[i] = NotShown
				continue
			}
			out[i] = r.value(key, item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for name, item := range v {
			inner := name
			if name == "value" {
				inner = key // An input is an object with its value.
			}
			out[name] = r.value(inner, item)
		}
		return out
	}
	return v
}

func (r *redaction) text(key, text string) string {
	switch {
	case reference.MatchString(text):
		return text
	case key == "data":
		// The file of a skill.
		data, _ := base64.StdEncoding.DecodeString(text)
		return fmt.Sprintf("%d bytes, sha256 %.12x", len(data), sha256.Sum256(data))
	case secretName.MatchString(key) || r.holdsSecret(text):
		r.hid = true
		return NotShown
	}
	shown := text
	for _, pattern := range inlineSecrets {
		shown = pattern.ReplaceAllString(shown, "${1}"+NotShown+"${2}")
	}
	r.hid = r.hid || shown != text
	return shown
}
