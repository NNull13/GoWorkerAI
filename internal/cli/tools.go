package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/cli/edit"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
)

// functionLanguages says the language of a file with code.
var functionLanguages = map[string]string{".go": "go", ".py": "python"}

// functionsCommand works with the tools made of code.
func functionsCommand(ctx context.Context, c *client.Client, args []string) error {
	yes := len(args) == 3 && args[0] == "on" && args[2] == "--yes"
	switch {
	case len(args) == 0 || len(args) == 1 && args[0] == "list":
		return answer(ctx)(c.Functions(ctx))
	case len(args) == 2 && args[0] == "show":
		f, err := functionNamed(ctx, c, args[1])
		if err != nil {
			return err
		}
		return printJSON(f)
	case len(args) == 3 && args[0] == "save":
		return saveFunction(ctx, c, args[1], args[2])
	case len(args) == 2 && args[0] == "check":
		check, err := c.CheckFunction(ctx, args[1])
		if err != nil {
			return err
		}
		if err := answer(ctx)(check, nil); err != nil {
			return err
		}
		if !check.Passed {
			return fmt.Errorf("the tool %s cannot be on yet", args[1])
		}
		return nil
	case len(args) == 3 && args[0] == "try":
		input, err := readFile(args[2])
		if err != nil {
			return err
		}
		if !json.Valid(input) {
			return usage(args[2] + " is not JSON")
		}
		return answer(ctx)(c.TryFunction(ctx, args[1], input))
	case len(args) == 2 && args[0] == "on" || yes:
		return answer(ctx)(c.PublishFunction(ctx, args[1], yes))
	case len(args) == 2 && args[0] == "discard":
		return answer(ctx)(c.DiscardFunction(ctx, args[1]))
	case len(args) == 2 && args[0] == "install":
		return answer(ctx)(c.InstallLanguage(ctx, args[1]))
	default:
		return usage(Usage("tools"))
	}
}

func readFile(path string) ([]byte, error) {
	if path == "-" {
		return io.ReadAll(io.LimitReader(os.Stdin, client.MaxFunctionBytes))
	}
	return os.ReadFile(path)
}

func functionNamed(ctx context.Context, c *client.Client, name string) (client.Function, error) {
	list, err := c.Functions(ctx)
	if err != nil {
		return client.Function{}, err
	}
	i := slices.IndexFunc(list.Functions, func(f client.Function) bool { return f.Name == name })
	if i < 0 {
		return client.Function{}, fmt.Errorf("%w: there is no tool %s", errNoFunction, name)
	}
	return list.Functions[i], nil
}

var errNoFunction = errors.New("not found")

// saveFunction keeps a draft from a file: the code alone, which leaves the rest
// as it was, or everything as "tools show" writes it.
func saveFunction(ctx context.Context, c *client.Client, name, path string) error {
	data, err := readFile(path)
	if err != nil {
		return err
	}
	var draft client.FunctionDraft
	if language := functionLanguages[filepath.Ext(path)]; language != "" {
		current, err := functionNamed(ctx, c, name)
		if err != nil && !errors.Is(err, errNoFunction) {
			return err
		}
		draft = current.FunctionDraft
		draft.Language, draft.Source, draft.Unread = language, string(data), false
	} else {
		// What the daemon works out from the code is there too, and is not needed.
		var f client.Function
		if err := json.NewDecoder(bytes.NewReader(data)).Decode(&f); err != nil {
			return usage(path + " is neither code (.go or .py) nor the JSON of goworker tools show")
		}
		draft = f.FunctionDraft
	}
	return answer(ctx)(c.SaveFunction(ctx, name, draft))
}

// secretsCommand names or sets what the tools of the agents sign in with.
func secretsCommand(ctx context.Context, c *client.Client, args []string) error {
	switch {
	case len(args) == 0 || len(args) == 1 && args[0] == "list":
		return answer(ctx)(c.Secrets(ctx))
	case len(args) == 2 && args[0] == "set":
		value, err := readPassword("Value of " + args[1])
		if err != nil {
			return usage(err.Error())
		}
		return answer(ctx)(c.SetSecret(ctx, args[1], value))
	default:
		return usage(Usage("secrets"))
	}
}

// connectionsCommand lists, tries or changes what the team can use outside the
// projects: mail, webhooks and MCP servers.
func connectionsCommand(ctx context.Context, deps Deps, c *client.Client, args []string) error {
	switch {
	case len(args) == 0 || len(args) == 1 && args[0] == "list":
		return listConnections(ctx, c)
	case len(args) == 1 && args[0] == "kinds":
		return listKinds(ctx)
	case len(args) == 2 && args[0] == "show":
		return showEntry(ctx, c, func(config edit.Document) (edit.Document, error) { return edit.Connection(config, args[1]) })
	case len(args) == 2 && args[0] == "try":
		e, err := openConfig(ctx, deps.Adapters, c)
		if err != nil {
			return err
		}
		connection, err := edit.Connection(e.config, args[1])
		if err != nil {
			return notFoundError{err}
		}
		return answer(ctx)(tryConnection(ctx, c, connection, nil))
	}
	read, err := readEdit(args[1:], "--key", "--to=")
	if err != nil {
		return err
	}
	switch {
	case args[0] == "add" && (len(read.names) == 1 || len(read.names) == 2):
		return addConnection(ctx, deps, c, read)
	case args[0] == "set" && len(read.names) == 1:
		return setConnection(ctx, deps, c, read)
	case args[0] == "remove" && len(read.names) == 1:
		name := read.names[0]
		return change(ctx, deps, c, read, "Removed the connection "+name+".", func(config edit.Document) error { return edit.RemoveConnection(config, name) })
	default:
		return usage(Usage("connections"))
	}
}

// addConnection adds a connection of a usual kind, once it works.
func addConnection(ctx context.Context, deps Deps, c *client.Client, read editArgs) error {
	kind, err := edit.FindKind(read.names[0])
	if err != nil {
		return usage(err.Error())
	}
	name := read.names[len(read.names)-1]
	e, err := openConfig(ctx, deps.Adapters, c)
	if err != nil {
		return err
	}
	if _, err := edit.Connection(e.config, name); err == nil {
		return invalidFileError{fmt.Errorf("there is already a connection %s: change it with set, or give this one another name", name)}
	}
	// A key that the daemon already keeps under that name serves too.
	kept, err := c.Secrets(ctx)
	if err != nil {
		return err
	}
	hasKey := slices.Contains(kept.Names, name)
	asksKey := read.switches["--key"] || kind.NeedsKey && !hasKey
	connection, err := edit.NewConnection(kind, name, asksKey || kind.NeedsKey, read.changes)
	if err != nil {
		return usage(err.Error())
	}
	return saveConnection(ctx, c, e, read, connection, name, asksKey, "Added the connection "+name+".")
}

// setConnection changes a connection, once it works with the change.
func setConnection(ctx context.Context, deps Deps, c *client.Client, read editArgs) error {
	name := read.names[0]
	e, err := openConfig(ctx, deps.Adapters, c)
	if err != nil {
		return err
	}
	connection, err := edit.SetConnection(e.config, name, read.switches["--key"], read.changes)
	if err != nil {
		return invalidFileError{err}
	}
	return saveConnection(ctx, c, e, read, connection, name, read.switches["--key"], "Changed the connection "+name+".")
}

// saveConnection tries a connection, keeps its key and publishes it. The trial
// of a webhook is a message that people read, so saving one does not try it.
func saveConnection(ctx context.Context, c *client.Client, e *editor, read editArgs, connection edit.Document, name string, asksKey bool, done string) error {
	var secrets map[string]string
	if asksKey {
		key, err := readPassword("Key of " + name)
		if err != nil {
			return usage("the key of " + name + " is missing: " + err.Error())
		}
		secrets = map[string]string{name: key}
	}
	if connection["kind"] != any("webhook") {
		trial, err := tryConnection(ctx, c, connection, secrets)
		if err != nil {
			return fmt.Errorf("the connection %s does not work, so nothing changed: %w", name, err)
		}
		found := edit.Found{Command: trial.Command}
		for _, tool := range trial.Tools {
			found.Tools = append(found.Tools, tool.Name)
			if tool.ReadOnly {
				found.ReadOnly = append(found.ReadOnly, tool.Name)
			}
		}
		if err := edit.Complete(connection, found); err != nil {
			return invalidFileError{err}
		}
	}
	edit.PutConnection(e.config, connection)
	var members []string
	if to := read.options["--to"]; to != "" {
		members = strings.Split(to, ",")
	}
	if err := edit.Grant(e.config, name, members); err != nil {
		return invalidFileError{err}
	}
	if len(secrets) > 0 && !read.switches["--dry-run"] {
		// The key goes first, so that the published tool can already sign in.
		if _, err := c.SetSecret(ctx, name, secrets[name]); err != nil {
			return err
		}
		if edit.Same(e.before, e.config) {
			return say(ctx, map[string]any{"revision": e.revision, "key": name}, "Changed the key of "+name+".\n")
		}
	}
	if len(edit.Holders(e.config, name)) == 0 {
		done += " Nobody has it yet: give it with goworker team set MEMBER tools+=" + name + "."
	}
	return e.publish(ctx, read, done)
}

func tryConnection(ctx context.Context, c *client.Client, connection edit.Document, secrets map[string]string) (client.ToolTrial, error) {
	definition, err := json.Marshal(connection)
	if err != nil {
		return client.ToolTrial{}, err
	}
	return c.TryTool(ctx, client.TryToolRequest{Tool: definition, Secrets: secrets})
}

func listConnections(ctx context.Context, c *client.Client) error {
	e, err := openConfig(ctx, nil, c)
	if err != nil {
		return err
	}
	list := edit.Connections(e.config)
	var b strings.Builder
	w := newTable(&b)
	_, _ = fmt.Fprintln(w, "CONNECTION\tKIND\tMEMBERS")
	for _, connection := range list {
		holders := edit.Holders(e.config, fmt.Sprint(connection["name"]))
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", connection["name"], connection["kind"], joinOrDash(holders))
		connection["members"] = holders
	}
	_ = w.Flush()
	outputOf(ctx).next(&b, "connections kinds")
	return say(ctx, map[string]any{"connections": list}, b.String())
}

func listKinds(ctx context.Context) error {
	var b strings.Builder
	w := newTable(&b)
	_, _ = fmt.Fprintln(w, "KIND\tFOR\tGIVE IT")
	for _, kind := range edit.Kinds() {
		needs := kind.Needs
		if kind.NeedsKey {
			needs = strings.TrimSpace(needs + " and its key on stdin")
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", kind.Name, kind.About, dashEmpty(strings.TrimPrefix(needs, "and ")))
	}
	_ = w.Flush()
	outputOf(ctx).next(&b, "connections add KIND [NAME] [FIELD=VALUE...] [--to MEMBER,...]")
	return say(ctx, map[string]any{"kinds": edit.Kinds()}, b.String())
}

// skillsCommand lists, adds or removes the skills that members can have.
func skillsCommand(ctx context.Context, deps Deps, c *client.Client, args []string) error {
	switch {
	case len(args) == 0 || len(args) == 1 && args[0] == "list":
		return listSkills(ctx, c)
	case len(args) < 2 || args[0] != "add" && args[0] != "remove":
		return usage(Usage("skills"))
	}
	read, err := readEdit(args[1:])
	if err != nil {
		return err
	}
	if len(read.names) != 1 || len(read.changes) > 0 {
		return usage(Usage("skills"))
	}
	if args[0] == "remove" {
		name := read.names[0]
		return change(ctx, deps, c, read, "Removed the skill "+name+".", func(config edit.Document) error { return edit.RemoveSkill(config, name) })
	}
	name, skill, err := manifest.LoadSkill(read.names[0])
	if err != nil {
		return invalidFileError{err}
	}
	return change(ctx, deps, c, read, "Added the skill "+name+". Give it with goworker team set MEMBER skills+="+name+".", func(config edit.Document) error {
		edit.PutSkill(config, name, skill)
		return nil
	})
}

func listSkills(ctx context.Context, c *client.Client) error {
	e, err := openConfig(ctx, nil, c)
	if err != nil {
		return err
	}
	type info struct {
		Name        string   `json:"name"`
		Description string   `json:"description"`
		Members     []string `json:"members"`
	}
	list := []info{}
	var b strings.Builder
	w := newTable(&b)
	_, _ = fmt.Fprintln(w, "SKILL\tMEMBERS\tFOR")
	for _, name := range edit.Names(e.config, "skills") {
		skill, err := edit.Entry(e.config, "skills", "skill", name)
		if err != nil {
			return err
		}
		one := info{Name: name, Description: fmt.Sprint(skill["description"]), Members: edit.SkillHolders(e.config, name)}
		list = append(list, one)
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", name, joinOrDash(one.Members), clip(one.Description, maxCell))
	}
	_ = w.Flush()
	return say(ctx, map[string]any{"skills": list}, b.String())
}
