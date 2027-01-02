package edit

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
)

// secretPrefix starts the reference to a key that the daemon keeps.
const secretPrefix = "secret:"

// Kind is a usual connection, ready to use.
type Kind struct {
	Name string `json:"name"`
	// Needs says what to give with it.
	Needs string `json:"needs,omitempty"`
	About string `json:"about"`
	// NeedsKey is for the ones that do not work without a key.
	NeedsKey bool `json:"needs_key"`

	url, command, variable string
}

// Kinds lists the usual connections. A server has the address that its service publishes.
func Kinds() []Kind {
	return []Kind{
		{Name: "mail", About: "Send mail to the addresses that you allow", Needs: "address=ME recipients=A,B [server=HOST:PORT]", NeedsKey: true},
		{Name: "webhook", About: "Send a message to an address, such as a channel", Needs: "description=TEXT", NeedsKey: true},
		{Name: "github", About: "Issues and pull requests of GitHub", NeedsKey: true, url: "https://api.githubcopilot.com/mcp/"},
		{Name: "linear", About: "Issues of Linear", NeedsKey: true, url: "https://mcp.linear.app/mcp"},
		{Name: "notion", About: "Pages of Notion", NeedsKey: true, command: "npx -y @notionhq/notion-mcp-server", variable: "NOTION_TOKEN"},
		{Name: "browser", About: "Open and use web pages", command: "npx -y @playwright/mcp@latest --headless"},
		{Name: "docs", About: "Current documentation of libraries", url: "https://mcp.context7.com/mcp"},
		{Name: "url", About: "Any MCP server with an address", Needs: "url=ADDRESS"},
		{Name: "command", About: "Any MCP server that is a program", Needs: `command="PROGRAM ARGUMENTS" [variable=NAME for its key]`},
	}
}

// FindKind returns a usual connection by name.
func FindKind(name string) (Kind, error) {
	var names []string
	for _, kind := range Kinds() {
		if kind.Name == name {
			return kind, nil
		}
		names = append(names, kind.Name)
	}
	return Kind{}, fmt.Errorf("there is no connection of the kind %s; the kinds are: %s", name, strings.Join(names, ", "))
}

// mailServers are the ones that send the mail of the usual providers.
var mailServers = map[string]string{
	"gmail.com": "smtp.gmail.com:465", "googlemail.com": "smtp.gmail.com:465", "icloud.com": "smtp.mail.me.com:587", "me.com": "smtp.mail.me.com:587",
	"yahoo.com": "smtp.mail.yahoo.com:465", "fastmail.com": "smtp.fastmail.com:465",
}

// NewConnection describes a connection of a kind. withKey says that it signs in
// with the secret that has its name.
func NewConnection(kind Kind, name string, withKey bool, changes []Change) (Document, error) {
	c := Document{"name": name, "kind": "mcp", "effect": false}
	switch kind.Name {
	case "mail", "webhook":
		c["kind"] = kind.Name
	default:
		c["mode"], c["protocol_version"] = "brokered", "2025-06-18"
		if kind.url != "" {
			c["url"] = kind.url
		}
		setCommand(c, kind.command)
	}
	return c, changeConnection(c, kind.variable, withKey, changes)
}

// SetConnection changes fields of a connection. withKey says that there is a new key for it.
func SetConnection(config Document, name string, withKey bool, changes []Change) (Document, error) {
	current, err := Connection(config, name)
	if err != nil {
		return nil, err
	}
	c, err := clone(current)
	if err != nil {
		return nil, err
	}
	variable := ""
	env, _ := c["env"].(Document)
	for key, value := range env {
		if text(value) == secretPrefix+name {
			variable = key
		}
	}
	return c, changeConnection(c, variable, withKey, changes)
}

func changeConnection(c Document, variable string, withKey bool, changes []Change) error {
	for _, change := range changes {
		switch change.Path {
		case "variable":
			variable = change.Value
			continue
		case "command":
			if change.Value == "" {
				return errors.New("command needs a program: use url= with another connection for an address")
			}
			setCommand(c, change.Value)
			continue
		}
		if err := setFields(c, reflect.TypeFor[manifest.Tool](), "a connection", []Change{change}); err != nil {
			return err
		}
	}
	if kind := text(c["kind"]); kind == "mail" && c["server"] == nil {
		_, domain, _ := strings.Cut(strings.ToLower(text(c["address"])), "@")
		server := mailServers[domain]
		if server == "" {
			return errors.New("a mail connection needs address=ME@DOMAIN, and server=HOST:PORT when its provider is not a usual one")
		}
		c["server"] = server
	}
	if !withKey {
		return nil
	}
	reference := secretPrefix + text(c["name"])
	if c["command"] == nil {
		c["credential"] = reference
		return nil
	}
	if variable == "" {
		return errors.New("a program reads its key from a variable: name it with variable=NAME")
	}
	return setFields(c, reflect.TypeFor[manifest.Tool](), "a connection", []Change{{Path: "env." + variable, Op: opSet, Value: reference}})
}

func setCommand(c Document, line string) {
	argv := words(line)
	if len(argv) == 0 {
		return
	}
	c["command"] = argv[0]
	delete(c, "args")
	if len(argv) > 1 {
		c["args"] = anyList(argv[1:])
	}
}

// Found is what a trial found out about a connection.
type Found struct {
	// Command is the path of its program.
	Command string
	// Tools are the ones that it offers, and ReadOnly those that change nothing.
	Tools, ReadOnly []string
}

// Complete puts in a connection what its trial found. Without a choice, the
// team gets the tools that change nothing.
func Complete(c Document, found Found) error {
	if c["kind"] != any("mcp") {
		return nil
	}
	if found.Command != "" {
		c["command"] = found.Command
	}
	chosen := stringsOf(c["expose"])
	if len(chosen) == 0 {
		if len(found.ReadOnly) == 0 {
			return fmt.Errorf("it works, but it does not say that any of its tools only reads: choose them with expose=A,B from: %s", strings.Join(found.Tools, ", "))
		}
		c["expose"] = anyList(found.ReadOnly)
	}
	for _, name := range chosen {
		if !slices.Contains(found.Tools, name) {
			return fmt.Errorf("it has no tool %s to expose; it has: %s", name, strings.Join(found.Tools, ", "))
		}
	}
	return nil
}

// Connections lists the connections among the tools.
func Connections(config Document) []Document {
	tools, _ := config["tools"].([]any)
	out := []Document{}
	for _, item := range tools {
		if t, ok := item.(Document); ok && slices.Contains([]string{"mail", "webhook", "mcp"}, text(t["kind"])) {
			out = append(out, t)
		}
	}
	return out
}

// Connection returns a connection by name.
func Connection(config Document, name string) (Document, error) {
	var names []string
	for _, c := range Connections(config) {
		if text(c["name"]) == name {
			return c, nil
		}
		names = append(names, text(c["name"]))
	}
	return nil, missing("connection", name, names)
}

// Holders names the members who have a tool, or part of it.
func Holders(config Document, name string) []string {
	return holders(config, "tools", func(grant string) bool { return isGrantOf(grant, name) })
}

// SkillHolders names the members who have a skill.
func SkillHolders(config Document, name string) []string {
	return holders(config, "skills", func(skill string) bool { return skill == name })
}

func holders(config Document, field string, is func(string) bool) []string {
	names := []string{}
	eachOf(config, "team", func(member string, m Document) {
		profile, err := entry(config, "profiles", "profile", text(m["profile"]))
		if err == nil && slices.ContainsFunc(stringsOf(profile[field]), is) {
			names = append(names, member)
		}
	})
	return names
}

// PutConnection adds a connection, or puts it in the place of the one with its name.
func PutConnection(config, c Document) {
	name := text(c["name"])
	tools, _ := config["tools"].([]any)
	i := slices.IndexFunc(tools, func(item any) bool {
		t, ok := item.(Document)
		return ok && text(t["name"]) == name
	})
	if i < 0 {
		config["tools"] = append(tools, c)
		return
	}
	tools[i] = c
	exposed := stringsOf(c["expose"])
	keepGrants(config, func(grant string) bool {
		return !isGrantOf(grant, name) || grant == name || grant == name+".*" || slices.Contains(exposed, strings.TrimPrefix(grant, name+"."))
	})
}

// RemoveConnection takes a connection out, and from the members who have it.
func RemoveConnection(config Document, name string) error {
	if _, err := Connection(config, name); err != nil {
		return err
	}
	var flows []string
	eachOf(config, "workflows", func(id string, workflow Document) {
		eachStep(workflow["steps"], func(step Document) {
			if text(step["tool"]) == name && !slices.Contains(flows, id) {
				flows = append(flows, id)
			}
		})
	})
	if len(flows) > 0 {
		return fmt.Errorf("the connection %s is used by the workflow %s: change that first", name, strings.Join(flows, ", "))
	}
	removeTool(config, name)
	return nil
}

// tool returns a tool of the configuration by name, or nil.
func tool(config Document, name string) Document {
	tools, _ := config["tools"].([]any)
	for _, item := range tools {
		if t, ok := item.(Document); ok && text(t["name"]) == name {
			return t
		}
	}
	return nil
}

// removeTool takes a tool out of the configuration and of the profiles that have it.
func removeTool(config Document, name string) {
	tools, _ := config["tools"].([]any)
	tools = slices.DeleteFunc(tools, func(item any) bool {
		t, ok := item.(Document)
		return ok && text(t["name"]) == name
	})
	if config["tools"] = tools; len(tools) == 0 {
		delete(config, "tools")
	}
	keepGrants(config, func(grant string) bool { return !isGrantOf(grant, name) })
}

// keepGrants leaves every profile with the grants that keep accepts.
func keepGrants(config Document, keep func(string) bool) {
	eachOf(config, "profiles", func(_ string, profile Document) {
		grants := slices.DeleteFunc(stringsOf(profile["tools"]), func(grant string) bool { return !keep(grant) })
		delete(profile, "tools")
		if len(grants) > 0 {
			profile["tools"] = anyList(grants)
		}
	})
}

func isGrantOf(grant, name string) bool {
	return grant == name || strings.HasPrefix(grant, name+".")
}

// PutSkill adds a skill, or puts it in the place of the one with its name.
func PutSkill(config Document, name string, skill manifest.Skill) {
	files := make([]any, len(skill.Files))
	for i, file := range skill.Files {
		files[i] = Document{"path": file.Path, "data": file.Data}
	}
	section(config, "skills")[name] = Document{"description": skill.Description, "files": files}
}

// RemoveSkill takes a skill out, and from the members who have it.
func RemoveSkill(config Document, name string) error {
	if _, err := entry(config, "skills", "skill", name); err != nil {
		return err
	}
	removeEntry(config, "skills", name)
	eachOf(config, "profiles", func(_ string, profile Document) {
		if profile["skills"] != nil {
			removeText(profile, "skills", name)
		}
	})
	return nil
}
