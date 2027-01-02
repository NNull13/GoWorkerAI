package edit

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
)

// launchName is the tool that lets a member start tasks.
const launchName = "task.submit"

// AddWorkflow adds a workflow from its definition, which can be empty, and
// some changes. It can run on every project unless it says where.
func AddWorkflow(config Document, name string, definition Document, changes []Change) error {
	if err := newEntry(config, "workflows", "workflow", name); err != nil {
		return err
	}
	section(config, "workflows")[name] = definition
	if err := SetWorkflow(config, name, changes); err != nil {
		return err
	}
	if definition["projects"] == nil {
		definition["projects"] = anyList(Names(config, "projects"))
	}
	return nil
}

// SetWorkflow changes fields of a workflow. A new step that says who does it is
// one for an agent.
func SetWorkflow(config Document, name string, changes []Change) error {
	workflow, err := entry(config, "workflows", "workflow", name)
	if err != nil {
		return err
	}
	if err := setFields(workflow, sectionType("workflows"), "a workflow", changes); err != nil {
		return err
	}
	eachStep(workflow["steps"], func(step Document) {
		if step["type"] == nil && (step["role"] != nil || step["profile"] != nil) {
			step["type"] = "agent"
		}
	})
	return nil
}

// ReplaceWorkflow gives a workflow another definition.
func ReplaceWorkflow(config Document, name string, definition Document) error {
	if _, err := entry(config, "workflows", "workflow", name); err != nil {
		return err
	}
	section(config, "workflows")[name] = definition
	return nil
}

// RenameWorkflow gives a workflow another name, also in all that names it.
func RenameWorkflow(config Document, from, to string) error {
	workflow, err := entry(config, "workflows", "workflow", from)
	if err != nil {
		return err
	}
	if err := newEntry(config, "workflows", "workflow", to); err != nil {
		return err
	}
	workflows := section(config, "workflows")
	delete(workflows, from)
	workflows[to] = workflow
	rename := func(object Document, field string) {
		if text(object[field]) == from {
			object[field] = to
		}
	}
	eachOf(config, "workflows", func(_ string, w Document) {
		eachStep(w["steps"], func(step Document) { rename(step, "workflow") })
	})
	eachOf(config, "triggers", func(_ string, trigger Document) {
		rename(trigger, "after")
		if target, ok := trigger["target"].(Document); ok {
			rename(target, "workflow")
		}
	})
	if launch := tool(config, launchName); launch != nil {
		names, _ := launch["workflows"].([]any)
		for i := range names {
			if text(names[i]) == from {
				names[i] = to
			}
		}
	}
	return nil
}

// RemoveWorkflow takes a workflow out, with the triggers that start it or wait
// for it, which it names, and the permission to launch it.
func RemoveWorkflow(config Document, name string) (triggers []string, err error) {
	if _, err := entry(config, "workflows", "workflow", name); err != nil {
		return nil, err
	}
	var senders []string
	eachOf(config, "workflows", func(other string, w Document) {
		eachStep(w["steps"], func(step Document) {
			if other != name && text(step["workflow"]) == name && !slices.Contains(senders, other) {
				senders = append(senders, other)
			}
		})
	})
	if len(senders) > 0 {
		return nil, fmt.Errorf("the workflow %s gets work from %s: change that first", name, strings.Join(senders, ", "))
	}
	eachOf(config, "triggers", func(id string, trigger Document) {
		target, _ := trigger["target"].(Document)
		if text(target["workflow"]) == name || text(trigger["after"]) == name {
			triggers = append(triggers, id)
		}
	})
	for _, id := range triggers {
		removeEntry(config, "triggers", id)
	}
	if launch := tool(config, launchName); launch != nil {
		removeText(launch, "workflows", name)
		if launch["workflows"] == nil {
			removeTool(config, launchName)
		}
	}
	removeEntry(config, "workflows", name)
	return triggers, nil
}

// Template is a workflow ready to add.
type Template struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// Templates lists the workflows of the example configurations in files. The
// template of a file has its name.
func Templates(files fs.FS) ([]Template, error) {
	paths, err := fs.Glob(files, "*.yaml")
	if err != nil {
		return nil, err
	}
	var out []Template
	for _, file := range paths {
		name := strings.TrimSuffix(path.Base(file), ".yaml")
		example, err := readTemplate(files, name)
		if err != nil {
			return nil, err
		}
		workflow, err := entry(example, "workflows", "workflow", name)
		if err != nil {
			return nil, err
		}
		out = append(out, Template{Name: name, Description: text(workflow["description"])})
	}
	return out, nil
}

func readTemplate(files fs.FS, name string) (Document, error) {
	raw, err := fs.ReadFile(files, name+".yaml")
	if err != nil {
		return nil, fmt.Errorf("there is no template %s: list them with goworker workflows templates", name)
	}
	return ReadDefinition(raw)
}

// AddTemplate adds the workflow of a template under a name, with the others that
// it sends work to. by is the member who does its steps; without it, whoever can
// change files does those that do, and one who only reads does the rest.
func AddTemplate(config Document, files fs.FS, template, name, by string, changes []Change) error {
	example, err := readTemplate(files, template)
	if err != nil {
		return err
	}
	names := map[string]string{template: name}
	for _, other := range Names(example, "workflows") {
		if other != template {
			names[other] = freeName(other, section(config, "workflows"))
		}
	}
	for _, own := range Names(example, "workflows") {
		workflow, err := entry(example, "workflows", "workflow", own)
		if err != nil {
			return err
		}
		delete(workflow, "projects")
		if err := staff(config, example, workflow, by); err != nil {
			return err
		}
		eachStep(workflow["steps"], func(step Document) {
			if to, ok := names[text(step["workflow"])]; ok {
				step["workflow"] = to
			}
		})
		if err := AddWorkflow(config, names[own], workflow, nil); err != nil {
			return err
		}
	}
	if err := SetWorkflow(config, name, changes); err != nil {
		return err
	}
	workflow, err := entry(config, "workflows", "workflow", name)
	if err != nil {
		return err
	}
	for _, id := range stringsOf(workflow["projects"]) {
		if project, err := entry(config, "projects", "project", id); err == nil && hasTests(project) {
			runTests(config, workflow)
		}
	}
	return nil
}

// staff puts members of the team in the steps of a template.
func staff(config, example, workflow Document, by string) error {
	var failed error
	eachStep(workflow["steps"], func(step Document) {
		id := text(step["profile"])
		if id == "" || failed != nil {
			return
		}
		sample, err := entry(example, "profiles", "profile", id)
		if err != nil {
			failed = err
			return
		}
		member, err := memberFor(config, by, sample["access"] != any(manifest.AccessReadOnly))
		if err != nil {
			failed = err
			return
		}
		step["profile"] = member["profile"]
		// Only the simulated agent ends without a change.
		if profile, err := entry(config, "profiles", "profile", text(member["profile"])); err == nil && profile["adapter"] != any("fake") {
			delete(step, "allow_empty")
		}
	})
	return failed
}

// memberFor is the member by name, or the best one for a step: who can edit and
// run commands for one that changes files, and who can only read, and has no
// tools of its own, for another.
func memberFor(config Document, by string, edits bool) (Document, error) {
	if by != "" {
		return entry(config, "team", "member", by)
	}
	var best Document
	most := -1
	eachOf(config, "team", func(_ string, member Document) {
		profile, err := entry(config, "profiles", "profile", text(member["profile"]))
		if err != nil {
			return
		}
		access, points := text(profile["access"]), 0
		switch {
		case edits && access == manifest.AccessEditAndRun, !edits && access == manifest.AccessReadOnly:
			points = 4
		case edits && access == manifest.AccessEdit:
			points = 2
		}
		if profile["tools"] == nil {
			points++
		}
		if points > most {
			best, most = member, points
		}
	})
	if best == nil {
		return nil, errors.New("the team has no members: add one with goworker team add")
	}
	return best, nil
}

// SetTrigger changes fields of a trigger, and adds it when it is new. It starts
// one task at a time unless it says otherwise.
func SetTrigger(config Document, id string, isNew bool, definition Document, changes []Change) error {
	switch err := newEntry(config, "triggers", "trigger", id); {
	case isNew && err != nil:
		return err
	case isNew || definition != nil:
		if definition == nil {
			definition = Document{}
		}
		section(config, "triggers")[id] = definition
	}
	trigger, err := entry(config, "triggers", "trigger", id)
	if err != nil {
		return err
	}
	for i, c := range changes {
		// What it starts is under target, which a person need not know.
		if c.first() == "workflow" || c.first() == "inputs" {
			changes[i].Path = "target." + c.Path
		}
	}
	if err := setFields(trigger, sectionType("triggers"), "a trigger", changes); err != nil {
		return err
	}
	if !isNew {
		return nil
	}
	if projects := Names(config, "projects"); trigger["project"] == nil && len(projects) > 0 {
		if len(projects) > 1 {
			return fmt.Errorf("say where it works with project=NAME: %s", strings.Join(projects, ", "))
		}
		trigger["project"] = projects[0]
	}
	if trigger["limits"] == nil {
		trigger["limits"] = Document{"max_open": count(1)}
		if trigger["source"] == any("webhook") {
			trigger["limits"] = Document{"max_per_day": count(20)}
		}
	}
	return nil
}

// RemoveTrigger takes a trigger out.
func RemoveTrigger(config Document, id string) error {
	if _, err := entry(config, "triggers", "trigger", id); err != nil {
		return err
	}
	removeEntry(config, "triggers", id)
	return nil
}
