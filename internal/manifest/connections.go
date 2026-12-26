package manifest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/mail"
	"net/url"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/functions"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const (
	// defaultProtocol is the version of MCP that a trial speaks when its
	// definition names none.
	defaultProtocol = "2025-06-18"
	// maxRecipients bounds who a mail tool may write to.
	maxRecipients = 50
	secretPrefix  = "secret:"
)

// ParseTool reads the definition of an MCP server, of a mail tool or of a webhook
// that need not be published. Its name, what it exposes and its effect may be missing.
// command returns the path of a program from its name.
func ParseTool(data []byte, command func(string) (string, error)) (workflows.Tool, error) {
	var t Tool
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&t); err != nil {
		return workflows.Tool{}, err
	}
	if t.Kind != "mcp" && t.Kind != "mail" && t.Kind != "webhook" {
		return workflows.Tool{}, fmt.Errorf("a tool of kind %q cannot be tried", t.Kind)
	}
	t.Effect = new(false)
	if t.Name == "" {
		t.Name = "new"
	}
	if t.Kind == "mcp" {
		// Trying it is what finds out which tools there are to expose.
		if len(t.Expose) == 0 {
			t.Expose = []string{"new"}
		}
		if t.Mode == "" {
			t.Mode = "brokered"
		}
		if t.ProtocolVersion == "" {
			t.ProtocolVersion = defaultProtocol
		}
		if t.URL == "" && t.Command != "" {
			path, err := command(t.Command)
			if err != nil {
				return workflows.Tool{}, fmt.Errorf("the program %s is not installed", t.Command)
			}
			t.Command = path
		}
	}
	var errs Errors
	configDTO{Tools: []Tool{t}}.validateTools(&errs, true)
	if len(errs) > 0 {
		return workflows.Tool{}, errs
	}
	return t.domain()
}

// mailFields are what a step of a workflow gives to a mail.
var mailFields = []functions.Field{{Name: "to", Type: functions.Text}, {Name: "subject", Type: functions.Text}, {Name: "body", Type: functions.Text}}

// mailSchema is the input schema of a mail tool.
func mailSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"to":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"subject": map[string]any{"type": "string", "maxLength": 200},
			"body":    map[string]any{"type": "string", "maxLength": 20000},
		},
		"required":             []any{"to", "subject", "body"},
		"additionalProperties": false,
	}
}

// webhookFields are what a step of a workflow gives to a webhook.
var webhookFields = []functions.Field{{Name: "body", Type: functions.Text}}

// webhookSchema is the input schema of a webhook tool.
func webhookSchema() map[string]any {
	return map[string]any{
		"type":                 "object",
		"properties":           map[string]any{"body": map[string]any{"type": "string", "maxLength": 20000}},
		"required":             []any{"body"},
		"additionalProperties": false,
	}
}

func isReference(v string) bool {
	if name, ok := strings.CutPrefix(v, secretPrefix); ok {
		return toolName.MatchString(name) && strings.Trim(name, ".") != ""
	}
	name, ok := strings.CutPrefix(v, "env:")
	return ok && envName.MatchString(name)
}

// validateConnection refuses the fields of another kind of tool, and a
// credential in the open.
func (t Tool) validateConnection(errs *Errors, p string) {
	if t.URL != "" && t.Kind != "mcp" {
		errs.add(CodeUnsupported, joinPath(p, "url"), "url is only supported on MCP servers")
	}
	if t.Kind != "mail" && (t.Address != "" || t.Server != "" || t.Recipients != nil) {
		errs.add(CodeUnsupported, joinPath(p, "address"), "address, server and recipients are only supported on mail tools")
	}
	if t.Credential == "" {
		return
	}
	if t.Kind != "mail" && t.Kind != "webhook" && t.URL == "" {
		errs.add(CodeUnsupported, joinPath(p, "credential"), "credential needs a url, a mail tool or a webhook")
	}
	if !isReference(t.Credential) {
		errs.add(CodeInvalidValue, joinPath(p, "credential"), "expected an env:VAR or secret:NAME reference")
	}
	for _, reserved := range reservedEnv {
		if t.Credential == "env:"+reserved {
			errs.add(CodeInvalidValue, joinPath(p, "credential"), "%s is reserved: tools are not told where an operator token is", reserved)
		}
	}
}

func (t Tool) validateRemote(errs *Errors, p string) {
	u, err := url.Parse(t.URL)
	local := err == nil && u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback())
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && !local) {
		errs.add(CodeInvalidValue, joinPath(p, "url"), "url must be an https address without a user, or http on this computer")
	}
	if t.Command != "" || len(t.Args) > 0 || len(t.Env) > 0 {
		errs.add(CodeConflict, joinPath(p, "url"), "a server has either a url or a command with args and env")
	}
	if t.Mode == "direct" {
		errs.add(CodeUnsupported, joinPath(p, "mode"), "a server with a url must be brokered")
	}
}

func (t Tool) validateMail(errs *Errors, p string) {
	if !isAddress(t.Address) {
		errs.add(CodeInvalidValue, joinPath(p, "address"), "address must be a mail address")
	}
	if host, port, err := net.SplitHostPort(t.Server); err != nil || host == "" || port == "" {
		errs.add(CodeInvalidValue, joinPath(p, "server"), "server must be host:port, such as smtp.gmail.com:465")
	}
	if t.Credential == "" {
		errs.add(CodeRequired, joinPath(p, "credential"), "credential is required")
	}
	if len(t.Recipients) == 0 || len(t.Recipients) > maxRecipients {
		errs.add(CodeInvalidValue, joinPath(p, "recipients"), "list between 1 and %d recipients", maxRecipients)
	}
	for i, r := range t.Recipients {
		if !isAddress(r) && (!strings.HasPrefix(r, "@") || !isAddress("x"+r)) {
			errs.add(CodeInvalidValue, indexPath(joinPath(p, "recipients"), i), "expected an address, or @domain for all of one")
		}
	}
	if t.InputSchema != nil {
		errs.add(CodeConflict, joinPath(p, "input_schema"), "a mail tool has a built-in input schema")
	}
}

func (t Tool) validateWebhook(errs *Errors, p string) {
	if t.Credential == "" {
		errs.add(CodeRequired, joinPath(p, "credential"), "credential is required: it references the address of the webhook")
	}
	t.validateDescription(errs, p)
	if t.InputSchema != nil {
		errs.add(CodeConflict, joinPath(p, "input_schema"), "a webhook has a built-in input schema")
	}
}

func isAddress(text string) bool {
	parsed, err := mail.ParseAddress(text)
	return err == nil && parsed.Address == text
}
