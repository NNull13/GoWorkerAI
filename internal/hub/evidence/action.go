package evidence

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/approval/risk"
)

// ActionStart is the audit payload of a workflow action's tool_started event.
type ActionStart struct {
	Step string `json:"step"`
	Tool string `json:"tool"`
	// Destination is where the action sends, without credentials.
	Destination   string `json:"destination,omitempty"`
	Data          string `json:"data,omitempty"`
	DataTruncated bool   `json:"data_truncated,omitempty"`
	Corrected     bool   `json:"corrected,omitempty"`
}

// ActionEnd is the action metadata on a step_completed or step_skipped event.
// Reason is empty when the handoff of the step holds the error.
type ActionEnd struct {
	Name   string `json:"name"`
	Result string `json:"result"`
	Reason string `json:"reason,omitempty"`
}

// ActionPreview removes credential fields at every level, also in texts that hold
// JSON, and masks recognized credentials in free text before bounding the preview.
func ActionPreview(data json.RawMessage, limit int) (string, bool) {
	var fields map[string]any
	if decodeNumbers(data, &fields) != nil || fields == nil {
		return "", false
	}
	safe, _ := json.Marshal(maskActionValue(fields))
	if len(safe) <= limit {
		return string(safe), false
	}
	for limit > 0 && !utf8.RuneStart(safe[limit]) {
		limit--
	}
	return string(safe[:limit]), true
}

// decodeNumbers decodes JSON and keeps its numbers as they are written.
func decodeNumbers(data []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	return decoder.Decode(into)
}

const redacted = "[redacted]"

var (
	privateKey = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`)
	// Unless the scheme takes one bare credential, it can be any part of the
	// header, so the rest of the line goes.
	authorizationHeader  = regexp.MustCompile(`(?i)((?:authorization|cookie)[\\"']*[ \t]*[:=][ \t\\"']*)(?:(\[?(?:bearer|basic|negotiate)[ \t]+)(?:\[redacted\]|[^\s"'\\\]]+)|[^\r\n]+)`)
	urlPassword          = regexp.MustCompile(`(\b[\w+.-]+://)[^:/?#\s@]*:[^/?#\s@]+@`)
	authorizationValue   = regexp.MustCompile(`(?i)\b(bearer|basic)(\s+)([a-z0-9+/_~.-]+=*)`)
	credentialAssignment = regexp.MustCompile(`(?i)([\w-]*(?:password|passwd|secret|api[-_ ]?key|token)["']?\s*[:=]\s*)("[^"\r\n]*"|'[^'\r\n]*'|[^\s\[\],;]+)`)
)

// SafeActionText masks recognized credentials in an action's free text.
func SafeActionText(text string) string {
	text = privateKey.ReplaceAllLiteralString(text, redacted)
	text = authorizationHeader.ReplaceAllString(text, "${1}${2}"+redacted)
	text = urlPassword.ReplaceAllString(text, "${1}"+redacted+"@")
	text = authorizationValue.ReplaceAllStringFunc(text, func(match string) string {
		fields := authorizationValue.FindStringSubmatch(match)
		value := strings.TrimRight(fields[3], ".")
		if strings.EqualFold(fields[1], "basic") {
			decoded, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(value, "="))
			if err != nil || !bytes.Contains(decoded, []byte(":")) {
				return match
			}
		} else if len(value) < 6 || !looksLikeCredential(value) {
			return match
		}
		return fields[1] + fields[2] + redacted + fields[3][len(value):]
	})
	text = credentialAssignment.ReplaceAllStringFunc(text, func(match string) string {
		fields := credentialAssignment.FindStringSubmatch(match)
		if strings.HasSuffix(strings.ToLower(strings.TrimSpace(fields[1])), "token:") && !looksLikeCredential(fields[2]) {
			return match
		}
		return fields[1] + redacted
	})
	return risk.RedactSecrets(text, redacted)
}

// Outside an authorization header, bare words after an authentication scheme or token label can be prose.
func looksLikeCredential(value string) bool {
	value = strings.TrimRight(value, ".")
	return len(value) >= 24 || strings.ContainsAny(value, "0123456789+/_~.-=\"'")
}

func maskActionValue(value any) any {
	switch v := value.(type) {
	case string:
		// The body of a webhook is a text that can hold a whole document.
		trimmed := strings.TrimSpace(v)
		if (strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")) && json.Valid([]byte(trimmed)) {
			var document any
			if decodeNumbers([]byte(trimmed), &document) == nil {
				safe, _ := json.Marshal(maskActionValue(document))
				return string(safe)
			}
		}
		return SafeActionText(v)
	case map[string]any:
		safe := make(map[string]any, len(v))
		for key, item := range v {
			field := strings.Map(func(r rune) rune {
				if unicode.IsLetter(r) {
					return unicode.ToLower(r)
				}
				return -1
			}, key)
			switch {
			case SafeActionText(key) != key:
				safe[redacted] = redacted
			case strings.Contains(field, "password"), strings.Contains(field, "passwd"), strings.Contains(field, "secret"),
				strings.Contains(field, "credential"), strings.Contains(field, "privatekey"), strings.Contains(field, "apikey"),
				strings.HasSuffix(field, "token"), strings.HasSuffix(field, "accesskey"), strings.HasSuffix(field, "authorization"),
				field == "auth", field == "cookie", field == "setcookie":
				safe[key] = redacted
			default:
				safe[key] = maskActionValue(item)
			}
		}
		return safe
	case []any:
		for i := range v {
			v[i] = maskActionValue(v[i])
		}
	}
	return value
}
