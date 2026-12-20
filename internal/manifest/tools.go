package manifest

import (
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/workflows"
)

// Tool is a manifest tool definition.
type Tool struct {
	Name            string            `json:"name"`
	Kind            string            `json:"kind"`
	Argv            []string          `json:"argv,omitempty"`
	InputSchema     map[string]any    `json:"input_schema,omitempty"`
	Timeout         string            `json:"timeout,omitempty"`
	Effect          *bool             `json:"effect,omitempty"`
	Env             map[string]string `json:"env,omitempty"`
	Command         string            `json:"command,omitempty"`
	Args            []string          `json:"args,omitempty"`
	ProtocolVersion string            `json:"protocol_version,omitempty"`
	Mode            string            `json:"mode,omitempty"`
	Expose          []string          `json:"expose,omitempty"`
}

func (t Tool) domain() (workflows.Tool, error) {
	d := workflows.Tool{Name: t.Name, Kind: t.Kind, Argv: slices.Clone(t.Argv), InputSchema: maps.Clone(t.InputSchema), Env: maps.Clone(t.Env), Command: t.Command, Args: slices.Clone(t.Args), ProtocolVersion: t.ProtocolVersion, Mode: t.Mode, Expose: slices.Clone(t.Expose)}
	if t.Effect != nil {
		d.Effect = *t.Effect
	}
	if t.Kind == "hub" && t.Name == "task.submit" {
		d.Effect = true
	}
	if t.Kind == "script" {
		var err error
		d.Timeout, err = parseDuration("tools.timeout", t.Timeout, 30*time.Second)
		if err != nil {
			return d, err
		}
	}
	return d, nil
}

var toolName = regexp.MustCompile(`^[a-z0-9_.-]{1,64}$`)
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (c configDTO) hasGrant(grant string) bool {
	for _, t := range c.Tools {
		if grant == t.Name {
			return true
		}
		if t.Kind == "mcp" && strings.HasPrefix(grant, t.Name+".") {
			suffix := strings.TrimPrefix(grant, t.Name+".")
			if suffix == "*" || slices.Contains(t.Expose, suffix) {
				return true
			}
		}
	}
	return false
}
func (c configDTO) validateTools(errs *Errors) {
	seen := map[string]bool{}
	for i, t := range c.Tools {
		p := indexPath("tools", i)
		if !toolName.MatchString(t.Name) {
			errs.add(CodeInvalidValue, joinPath(p, "name"), "invalid tool name")
		}
		if seen[t.Name] {
			errs.add(CodeInvalidValue, joinPath(p, "name"), "duplicate tool name")
		}
		seen[t.Name] = true
		switch t.Kind {
		case "hub":
			if !slices.Contains([]string{"task.submit", "task.status", "task.note"}, t.Name) {
				errs.add(CodeInvalidValue, joinPath(p, "name"), "unknown hub tool")
			}
		case "script":
			if len(t.Argv) == 0 || !filepath.IsAbs(t.Argv[0]) {
				errs.add(CodeInvalidValue, joinPath(p, "argv"), "first argument must be an absolute path")
			}
			if t.InputSchema == nil {
				errs.add(CodeRequired, joinPath(p, "input_schema"), "schema is required")
			} else {
				validateSchema(errs, joinPath(p, "input_schema"), t.InputSchema)
				if typ, ok := t.InputSchema["type"].(string); !ok || typ != "object" {
					errs.add(CodeInvalidValue, joinPath(p, "input_schema.type"), "root schema type must be object")
				}
			}
			if t.Timeout != "" {
				checkDuration(errs, joinPath(p, "timeout"), t.Timeout, 10*time.Minute)
			}
		case "mcp":
			if !filepath.IsAbs(t.Command) {
				errs.add(CodeInvalidValue, joinPath(p, "command"), "command must be an absolute path")
			}
			if t.ProtocolVersion == "" {
				errs.add(CodeRequired, joinPath(p, "protocol_version"), "protocol version is required")
			}
			if t.Mode != "brokered" && t.Mode != "direct" {
				errs.add(CodeInvalidValue, joinPath(p, "mode"), "mode must be brokered or direct")
			}
			if len(t.Expose) == 0 {
				errs.add(CodeRequired, joinPath(p, "expose"), "expose must not be empty")
			}
		default:
			errs.add(CodeInvalidValue, joinPath(p, "kind"), "unknown tool kind")
		}
		if (t.Kind == "script" || t.Kind == "mcp") && t.Effect == nil {
			errs.add(CodeRequired, joinPath(p, "effect"), "effect is required")
		}
		for k, v := range t.Env {
			if !envName.MatchString(k) || !strings.HasPrefix(v, "env:") || !envName.MatchString(strings.TrimPrefix(v, "env:")) {
				errs.add(CodeInvalidValue, joinPath(joinPath(p, "env"), k), "expected an env:VAR reference")
			}
		}
	}
}
func validateSchema(errs *Errors, path string, schema map[string]any) {
	for k, v := range schema {
		p := joinPath(path, k)
		switch k {
		case "type":
			s, ok := v.(string)
			if !ok || !slices.Contains([]string{"object", "string", "number", "integer", "boolean", "array"}, s) {
				errs.add(CodeInvalidValue, p, "unsupported schema type")
			}
		case "properties":
			m, ok := v.(map[string]any)
			if !ok {
				errs.add(CodeInvalidValue, p, "expected object")
				continue
			}
			for name, x := range m {
				child, ok := x.(map[string]any)
				if !ok {
					errs.add(CodeInvalidValue, joinPath(p, name), "expected schema object")
				} else {
					validateSchema(errs, joinPath(p, name), child)
				}
			}
		case "items":
			m, ok := v.(map[string]any)
			if !ok {
				errs.add(CodeInvalidValue, p, "expected schema object")
			} else {
				validateSchema(errs, p, m)
			}
		case "required":
			a, ok := v.([]any)
			if !ok {
				errs.add(CodeInvalidValue, p, "expected list of strings")
				continue
			}
			for _, x := range a {
				if _, ok := x.(string); !ok {
					errs.add(CodeInvalidValue, p, "expected list of strings")
					break
				}
			}
		case "additionalProperties":
			if b, ok := v.(bool); !ok || b {
				errs.add(CodeInvalidValue, p, "only false is supported")
			}
		case "enum":
			if a, ok := v.([]any); !ok || len(a) == 0 {
				errs.add(CodeInvalidValue, p, "expected non-empty list")
			}
		case "maxLength":
			n := fmt.Sprint(v)
			if !regexp.MustCompile(`^[0-9]+$`).MatchString(n) {
				errs.add(CodeInvalidValue, p, "expected non-negative integer")
			}
		default:
			errs.add(CodeUnsupported, p, "unsupported schema keyword")
		}
	}
}
