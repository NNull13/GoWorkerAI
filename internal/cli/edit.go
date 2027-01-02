package cli

import (
	"bytes"
	"cmp"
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
	"github.com/NNull13/GoWorkerAI/v2/client/repository"
	"github.com/NNull13/GoWorkerAI/v2/internal/cli/edit"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
)

// editVerbs are the subcommands that change an entry of the configuration.
var editVerbs = []string{"add", "set", "remove"}

// editArgs are the arguments of a command that changes the configuration.
type editArgs struct {
	names   []string
	changes []edit.Change
	// options holds the options that take a value, and switches the others.
	options  map[string]string
	switches map[string]bool
}

// readEdit reads the names, the FIELD=VALUE changes and the options of a command
// that changes the configuration, in any order. extra names the options that
// only this command has; the ones that take a value end in "=".
func readEdit(args []string, extra ...string) (editArgs, error) {
	allowed := append([]string{"--yes", "--repin", "--dry-run"}, extra...)
	out := editArgs{options: map[string]string{}, switches: map[string]bool{}}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		change, isChange := edit.ParseChange(arg)
		switch {
		case isChange:
			if change.Value == "-" {
				data, err := readStdin()
				if err != nil {
					return out, err
				}
				change.Value = strings.TrimRight(string(data), "\r\n")
			}
			out.changes = append(out.changes, change)
		case !strings.HasPrefix(arg, "-"):
			out.names = append(out.names, arg)
		case slices.Contains(allowed, arg):
			out.switches[arg] = true
		case slices.Contains(allowed, arg+"=") && i+1 < len(args):
			i++
			out.options[arg] = args[i]
		default:
			return out, usage("unknown option, or one without its value: " + arg)
		}
	}
	return out, nil
}

// maxDefinition is how much a definition can take, as much as a manifest.
const maxDefinition = manifest.MaxManifestBytes

func readStdin() ([]byte, error) {
	if promptIsTTY() {
		fmt.Fprintln(promptOut, "Write it, and end with Ctrl-D.")
	}
	return io.ReadAll(io.LimitReader(promptIn, maxDefinition))
}

// definition reads the file of --file, or returns nil without one. in is the
// section where a whole configuration has it.
func (a editArgs) definition(in, name string) (edit.Document, error) {
	path, ok := a.options["--file"]
	if !ok {
		return nil, nil
	}
	var data []byte
	var err error
	if path == "-" {
		data, err = readStdin()
	} else {
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, err
	}
	d, err := edit.ReadDefinition(data)
	if err != nil {
		return nil, invalidFileError{fmt.Errorf("%s: %w", path, err)}
	}
	if _, whole := d[in].(edit.Document); whole && in == "team" {
		return edit.Member(d, name)
	}
	return edit.Definition(d, in, name)
}

// editor changes the published configuration.
type editor struct {
	client   *client.Client
	adapters manifest.Adapters
	config   edit.Document
	// before is the configuration as it was, and revision its ID, or none.
	before   edit.Document
	revision string
}

// openConfig reads the published configuration. Without one, it starts an empty one.
func openConfig(ctx context.Context, adapters manifest.Adapters, c *client.Client) (*editor, error) {
	e := &editor{client: c, adapters: adapters, revision: "none"}
	data := []byte(`{"apiVersion":"goworker/v1"}`)
	rev, err := c.GetConfig(ctx)
	if api, ok := errors.AsType[*client.APIError](err); err != nil && (!ok || api.Code != codeNotFound) {
		return nil, err
	}
	if err == nil {
		data, e.revision = rev.Data, rev.ID
	}
	if e.before, err = edit.Read(data); err != nil {
		return nil, err
	}
	e.config, err = edit.Read(data)
	return e, err
}

// publish checks the changed configuration and publishes it, or with --dry-run
// shows what it would change. done says what changed.
func (e *editor) publish(ctx context.Context, args editArgs, done string) error {
	if edit.Same(e.before, e.config) {
		return say(ctx, map[string]any{"revision": e.revision, "unchanged": true}, "The configuration already says that.\n")
	}
	var payload bytes.Buffer
	encoder := json.NewEncoder(&payload)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(e.config); err != nil {
		return err
	}
	catalog, snapshot, err := manifest.ParseSnapshot(payload.Bytes(), e.adapters)
	if err != nil {
		return invalidFileError{fmt.Errorf("nothing was published, because the configuration would not be valid: %w", err)}
	}
	p := publication{
		payload: snapshot, catalog: catalog, expect: e.revision, known: e.warnings(),
		repin: args.switches["--repin"], confirm: args.switches["--yes"], done: done + "\n",
	}
	if args.switches["--dry-run"] {
		return showChanges(ctx, e.client, p)
	}
	return publish(ctx, e.client, p)
}

// warnings are those of the configuration as it was, which say nothing new.
func (e *editor) warnings() []string {
	data, err := json.Marshal(e.before)
	if err != nil {
		return nil
	}
	catalog, err := manifest.Parse(data, e.adapters)
	if err != nil {
		return nil // Nothing was published before.
	}
	return manifest.Warnings(catalog)
}

// change reads the published configuration, changes it and publishes it.
func change(ctx context.Context, deps Deps, c *client.Client, args editArgs, done string, apply func(config edit.Document) error) error {
	e, err := openConfig(ctx, deps.Adapters, c)
	if err != nil {
		return err
	}
	if err := apply(e.config); err != nil {
		return invalidFileError{err}
	}
	return e.publish(ctx, args, done)
}

// setConfig changes any field of the configuration.
func setConfig(ctx context.Context, adapters manifest.Adapters, c *client.Client, args []string) error {
	read, err := readEdit(args)
	if err != nil {
		return err
	}
	if len(read.names) != 0 || len(read.changes) == 0 {
		return usage(Usage("config"))
	}
	return change(ctx, Deps{Adapters: adapters}, c, read, "Changed the configuration.", func(config edit.Document) error {
		return edit.SetFields(config, read.changes)
	})
}

// showEntry prints one entry of the published configuration.
func showEntry(ctx context.Context, c *client.Client, find func(config edit.Document) (edit.Document, error)) error {
	e, err := openConfig(ctx, nil, c)
	if err != nil {
		return err
	}
	found, err := find(e.config)
	if err != nil {
		return notFoundError{err}
	}
	return answer(ctx)(found, nil)
}

// notFoundError is a name that the configuration does not have.
type notFoundError struct{ error }

func (notFoundError) ExitCode() int   { return 3 }
func (e notFoundError) Unwrap() error { return e.error }

// oneName returns the only name of the arguments, or the usage of the command.
func (a editArgs) oneName(command string) (string, error) {
	if len(a.names) != 1 {
		return "", usage(Usage(command))
	}
	return a.names[0], nil
}

// editMember adds, changes or removes a member of the team.
func editMember(ctx context.Context, deps Deps, c *client.Client, verb string, args []string) error {
	read, err := readEdit(args, "--file=", "--like=")
	if err != nil {
		return err
	}
	name, err := read.oneName("team")
	if err != nil {
		return err
	}
	definition, err := read.definition("team", name)
	if err != nil {
		return err
	}
	switch verb {
	case "add":
		return change(ctx, deps, c, read, "Added the member "+name+".", func(config edit.Document) error {
			if definition == nil {
				return edit.AddMember(config, name, read.options["--like"], read.changes)
			}
			return edit.DefineMember(config, name, definition, read.changes)
		})
	case "set":
		return change(ctx, deps, c, read, "Changed the member "+name+".", func(config edit.Document) error {
			if definition != nil {
				if err := edit.ReplaceMember(config, name, definition); err != nil {
					return err
				}
			}
			return edit.SetMember(config, name, read.changes)
		})
	case "remove":
		return change(ctx, deps, c, read, "Removed the member "+name+".", func(config edit.Document) error { return edit.RemoveMember(config, name) })
	default:
		return usage(Usage("team"))
	}
}

// editWorkflow adds, changes, renames or removes a workflow.
func editWorkflow(ctx context.Context, deps Deps, c *client.Client, verb string, args []string) error {
	read, err := readEdit(args, "--file=", "--template=", "--by=")
	if err != nil {
		return err
	}
	if verb == "rename" && len(read.names) == 2 {
		from, to := read.names[0], read.names[1]
		return change(ctx, deps, c, read, "Renamed the workflow "+from+" to "+to+".", func(config edit.Document) error {
			return edit.RenameWorkflow(config, from, to)
		})
	}
	template := read.options["--template"]
	if verb == "add" && len(read.names) == 0 && template != "" {
		read.names = []string{template}
	}
	name, err := read.oneName("workflows")
	if err != nil {
		return err
	}
	definition, err := read.definition("workflows", name)
	if err != nil {
		return err
	}
	switch verb {
	case "add":
		return change(ctx, deps, c, read, "Added the workflow "+name+".", func(config edit.Document) error {
			if template != "" {
				return edit.AddTemplate(config, deps.Templates, template, name, read.options["--by"], read.changes)
			}
			if definition == nil {
				definition = edit.Document{}
			}
			return edit.AddWorkflow(config, name, definition, read.changes)
		})
	case "set":
		return change(ctx, deps, c, read, "Changed the workflow "+name+".", func(config edit.Document) error {
			if definition != nil {
				if err := edit.ReplaceWorkflow(config, name, definition); err != nil {
					return err
				}
			}
			return edit.SetWorkflow(config, name, read.changes)
		})
	case "remove":
		return change(ctx, deps, c, read, "Removed the workflow "+name+".", func(config edit.Document) error {
			triggers, err := edit.RemoveWorkflow(config, name)
			if len(triggers) > 0 {
				printWarnings([]string{"its triggers go with it: " + strings.Join(triggers, ", ")})
			}
			return err
		})
	default:
		return usage(Usage("workflows"))
	}
}

// editTrigger adds, changes or removes a trigger.
func editTrigger(ctx context.Context, deps Deps, c *client.Client, verb string, args []string) error {
	read, err := readEdit(args, "--file=")
	if err != nil {
		return err
	}
	name, err := read.oneName("triggers")
	if err != nil {
		return err
	}
	definition, err := read.definition("triggers", name)
	if err != nil {
		return err
	}
	switch verb {
	case "add", "set":
		done := "Changed the trigger " + name + "."
		if verb == "add" {
			done = "Added the trigger " + name + "."
		}
		return change(ctx, deps, c, read, done, func(config edit.Document) error {
			return edit.SetTrigger(config, name, verb == "add", definition, read.changes)
		})
	case "remove":
		return change(ctx, deps, c, read, "Removed the trigger "+name+".", func(config edit.Document) error { return edit.RemoveTrigger(config, name) })
	default:
		return usage(Usage("triggers"))
	}
}

// projectsCommand lists or changes the projects that the team works on.
func projectsCommand(ctx context.Context, deps Deps, c *client.Client, args []string) error {
	if len(args) == 0 || len(args) == 1 && args[0] == "list" {
		return listProjects(ctx, c)
	}
	if len(args) == 2 && args[0] == "show" {
		return showEntry(ctx, c, func(config edit.Document) (edit.Document, error) {
			return edit.Entry(config, "projects", "project", args[1])
		})
	}
	read, err := readEdit(args[1:], "--file=")
	if err != nil {
		return err
	}
	if args[0] == "add" {
		return addProject(ctx, deps, c, read)
	}
	name, err := read.oneName("projects")
	if err != nil {
		return err
	}
	for i := range read.changes {
		if read.changes[i].Path == "root" && read.changes[i].Value != "" {
			if read.changes[i].Value, err = repository.Root(ctx, read.changes[i].Value); err != nil {
				return err
			}
		}
	}
	definition, err := read.definition("projects", name)
	if err != nil {
		return err
	}
	switch args[0] {
	case "set":
		return change(ctx, deps, c, read, "Changed the project "+name+".", func(config edit.Document) error {
			if definition != nil {
				if err := edit.ReplaceProject(config, name, definition); err != nil {
					return err
				}
			}
			return edit.SetProject(config, name, read.changes)
		})
	case "remove":
		return change(ctx, deps, c, read, "Removed the project "+name+". Its folder stays as it is.", func(config edit.Document) error { return edit.RemoveProject(config, name) })
	default:
		return usage(Usage("projects"))
	}
}

// addProject adds the repository that holds a folder, with the commands that
// its files tell.
func addProject(ctx context.Context, deps Deps, c *client.Client, read editArgs) error {
	if len(read.names) < 1 || len(read.names) > 2 {
		return usage(Usage("projects"))
	}
	root, err := repository.Root(ctx, read.names[0])
	if err != nil {
		return err
	}
	if root, err = filepath.Abs(root); err != nil {
		return err
	}
	name := repository.ProjectID(root)
	if len(read.names) == 2 {
		name = read.names[1]
	}
	language := repository.DetectLanguage(root)
	done := "Added the project " + name + "."
	if language.Name != "" {
		done += " It looks like " + language.Name + ": change its commands with goworker projects set " + name + " check=COMMAND."
	}
	return change(ctx, deps, c, read, done, func(config edit.Document) error {
		return edit.AddProject(config, name, edit.NewProject{Root: root, Setup: language.Setup, Check: language.Check}, read.changes)
	})
}

func listProjects(ctx context.Context, c *client.Client) error {
	e, err := openConfig(ctx, nil, c)
	if err != nil {
		return err
	}
	out := map[string]any{"projects": map[string]any{}}
	var b strings.Builder
	w := newTable(&b)
	_, _ = fmt.Fprintln(w, "PROJECT\tFOLDER\tTESTS")
	for _, name := range edit.Names(e.config, "projects") {
		project, err := edit.Entry(e.config, "projects", "project", name)
		if err != nil {
			return err
		}
		out["projects"] = e.config["projects"]
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", name, project["root"], cmp.Or(edit.CommandText(project["check"]), "-"))
	}
	_ = w.Flush()
	return say(ctx, out, b.String())
}
