package evidence

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestActionPreview(t *testing.T) {
	t.Parallel()
	raw := json.RawMessage(`{"body":[{"apiKey":"hidden","Authorization":"hidden"},"Bearer secret-value","public","https://user:hidden@example.org","secret:private"],"number":9007199254740993}`)
	got, cut := ActionPreview(raw, 2048)
	want := `{"body":[{"Authorization":"[redacted]","apiKey":"[redacted]"},"Bearer [redacted]","public","https://[redacted]@example.org","secret:[redacted]"],"number":9007199254740993}`
	if got != want || cut {
		t.Fatalf("preview = %q, cut = %t", got, cut)
	}
	raw = json.RawMessage(`{"body":" {\"cookie\":\"session=shortsecret\",\"id\":9007199254740993,\"inner\":\"[{\\\"auth\\\":\\\"shortsecret\\\"}]\"}","text":"{cookie}","to":"Cookie: session=shortsecret"}`)
	want = `{"body":"{\"cookie\":\"[redacted]\",\"id\":9007199254740993,\"inner\":\"[{\\\"auth\\\":\\\"[redacted]\\\"}]\"}","text":"{cookie}","to":"Cookie: [redacted]"}`
	if got, cut = ActionPreview(raw, 2048); got != want || cut {
		t.Fatalf("preview of a JSON text = %s, cut = %t", got, cut)
	}
	got, cut = ActionPreview(json.RawMessage(`{"text":"Basic users `+strings.Repeat("á", 40)+`","password":"hidden"}`), 46)
	if !cut || len(got) > 46 || !utf8.ValidString(got) || !strings.Contains(got, "Basic users") || strings.Contains(got, "hidden") {
		t.Fatalf("bounded preview = %q, cut = %t", got, cut)
	}
}

func TestSafeActionText(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, input, want string
	}{
		{"ssh username", "cannot reach ssh://git@github.com/acme/app.git", "cannot reach ssh://git@github.com/acme/app.git"},
		{"authentication error", "Basic authentication is required", "Basic authentication is required"},
		{"expired token", "invalid token: expired", "invalid token: expired"},
		{"punctuated token error", "invalid token: expired.", "invalid token: expired."},
		{"environment name", "deploy env:production", "deploy env:production"},
		{"plain text", "Basic users " + strings.Repeat("can read the logs ", 200), "Basic users " + strings.Repeat("can read the logs ", 200)},
		{"url password", "access denied for https://user:p%40ss@example.org/path", "access denied for https://[redacted]@example.org/path"},
		{"bearer", "remote refused Bearer secret-value", "remote refused Bearer [redacted]"},
		{"header with a word", "refused Authorization: Bearer secretvalue for ana", "refused Authorization: Bearer [redacted] for ana"},
		{"header with a basic word", "proxy-authorization: basic secretvalue", "proxy-authorization: basic [redacted]"},
		{"header without a scheme", "Authorization: secretvalue other\nnext line", "Authorization: [redacted]\nnext line"},
		{"header with parameters", "Authorization: Digest username=\"ana\", response=\"secretvalue\"", "Authorization: [redacted]"},
		{"header with a named token", "Authorization: Token token=\"secretvalue\"", "Authorization: [redacted]"},
		{"header in JSON", `{"Authorization":"Bearer secretvalue","id":"1"}`, `{"Authorization":"Bearer [redacted]","id":"1"}`},
		{"header in escaped JSON", `{\"Authorization\": \"Bearer secretvalue\"}`, `{\"Authorization\": \"Bearer [redacted]\"}`},
		{"header in a Go map", "map[Authorization:[Bearer secretvalue]]", "map[Authorization:[Bearer [redacted]]]"},
		{"scheme in prose", "Bearer authentication is required", "Bearer authentication is required"},
		{"basic", "remote refused Basic dXNlcjpwYXNz.", "remote refused Basic [redacted]."},
		{"quoted password", "remote refused password=\"top secret\" on login", "remote refused password=[redacted] on login"},
		{"token", "get token=secret on login", "get token=[redacted] on login"},
		{"prefixed names", "refused client_secret=abcdef and access_token=abcdef", "refused client_secret=[redacted] and access_token=[redacted]"},
		{"json answer", `refused {"password":"abcdef","token": "abcdef"}`, `refused {"password":[redacted],"token": [redacted]}`},
		{"api key", "remote refused api key: abc123", "remote refused api key: [redacted]"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := SafeActionText(tt.input); got != tt.want {
				t.Errorf("safe text = %q, want %q", got, tt.want)
			}
			if got := SafeActionText(tt.want); got != tt.want {
				t.Errorf("second pass = %q, want %q", got, tt.want)
			}
		})
	}
}
