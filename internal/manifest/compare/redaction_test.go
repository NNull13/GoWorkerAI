package compare

import "testing"

func TestRedaction(t *testing.T) {
	for _, tt := range []struct{ name, key, text, want string }{
		{"plain", "prompt", "Fix the token parser.", "Fix the token parser."},
		{"reference", "credential", "env:SMTP_PASSWORD", "env:SMTP_PASSWORD"},
		{"not a reference", "credential", "hunter2", NotShown},
		{"name of an input", "api_key", "hunter2", NotShown},
		{"variable of a script", "argv", "API_TOKEN=hunter2 run", "API_TOKEN=" + NotShown + " run"},
		{"quoted", "argv", `password: "two words" x`, "password: " + NotShown + " x"},
		{"flag", "argv", "login --password hunter2 -v", "login --password " + NotShown + " -v"},
		{"header", "argv", "Authorization: Bearer hunter2hunter2", "Authorization: Bearer " + NotShown},
		{"address", "url", "https://me:hunter2@x.dev/a?k=hunter2", "https://" + NotShown + "@x.dev/a?" + NotShown},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := redaction{holdsSecret: func(string) bool { return false }}
			if got := r.value(tt.key, tt.text); got != tt.want || r.hid != (tt.want != tt.text) {
				t.Errorf("value = %q (hid %t), want %q", got, r.hid, tt.want)
			}
		})
	}
}
