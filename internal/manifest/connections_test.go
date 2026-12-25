package manifest

import (
	"errors"
	"strings"
	"testing"
)

func TestParseTool(t *testing.T) {
	path := func(name string) (string, error) {
		if name == "npx" {
			return "/bin/npx", nil
		}
		return "", errors.New("missing")
	}
	const mail = `"kind":"mail","address":"team@example.com","server":"smtp.example.com:465","credential":"secret:mail","recipients":["boss@example.com","@friends.org"]`
	for _, tt := range []struct{ name, definition, want string }{
		{"program", `{"kind":"mcp","command":"npx","args":["-y","x"],"env":{"KEY":"secret:x"}}`, ""},
		{"address", `{"kind":"mcp","url":"https://mcp.example.com/mcp","credential":"secret:x"}`, ""},
		{"address of this computer", `{"kind":"mcp","url":"http://127.0.0.1:3000/mcp"}`, ""},
		{"mail", `{` + mail + `}`, ""},
		{"missing program", `{"kind":"mcp","command":"nope"}`, "nope is not installed"},
		{"plain address", `{"kind":"mcp","url":"http://mcp.example.com"}`, "https address"},
		{"address with a password", `{"kind":"mcp","url":"https://a:b@mcp.example.com"}`, "https address"},
		{"both", `{"kind":"mcp","url":"https://mcp.example.com","args":["x"]}`, "either a url or a command"},
		{"direct address", `{"kind":"mcp","url":"https://mcp.example.com","mode":"direct"}`, "must be brokered"},
		{"open credential", `{"kind":"mcp","url":"https://mcp.example.com","credential":"hunter2"}`, "secret:NAME"},
		{"path in a secret", `{"kind":"mcp","url":"https://mcp.example.com","credential":"secret:../hub"}`, "secret:NAME"},
		{"operator token", `{"kind":"mcp","url":"https://mcp.example.com","credential":"env:GOWORKER_STATE_DIR"}`, "reserved"},
		{"bad recipient", strings.Replace(`{`+mail+`}`, "boss@example.com", "everyone", 1), "@domain"},
		{"no recipients", `{"kind":"mail","address":"team@example.com","server":"smtp.example.com:465","credential":"secret:mail"}`, "recipients"},
		{"script", `{"kind":"script"}`, "cannot be tried"},
		{"unknown field", `{"kind":"mcp","password":"x"}`, "password"},
	} {
		tool, err := ParseTool([]byte(tt.definition), path)
		if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
			t.Errorf("%s: %v, want %q", tt.name, err, tt.want)
		}
		if tt.name == "program" && tool.Command != "/bin/npx" {
			t.Errorf("command = %q", tool.Command)
		}
	}
}
