package edit

import (
	"fmt"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
)

// NewProject is a project to add: its folder and the commands found for it.
type NewProject struct {
	Root         string
	Setup, Check []string
}

// AddProject adds a project for the whole team: every workflow can run on it,
// those that make changes run its tests, and whoever launches tasks can launch
// them there.
func AddProject(config Document, name string, project NewProject, changes []Change) error {
	if err := newEntry(config, "projects", "project", name); err != nil {
		return err
	}
	before := Names(config, "projects")
	added := Document{"root": project.Root, "max_parallel": count(number(config["max_slots"]))}
	if project.Setup != nil {
		added["setup"] = Document{"argv": anyList(project.Setup), "timeout": "10m"}
	}
	if project.Check != nil {
		added["check"] = Document{"argv": anyList(project.Check), "timeout": "10m"}
	}
	if err := setFields(added, sectionType("projects"), "a project", changes); err != nil {
		return err
	}
	section(config, "projects")[name] = added
	eachOf(config, "workflows", func(_ string, workflow Document) {
		list, _ := workflow["projects"].([]any)
		workflow["projects"] = append(list, name)
	})
	if launch := tool(config, launchName); launch != nil && launch["workflows"] != nil && (launch["projects"] != nil || len(before) == 1) {
		list, ok := launch["projects"].([]any)
		if !ok {
			list = anyList(before)
		}
		launch["projects"] = append(list, name)
	}
	if hasTests(added) {
		startTests(config, name)
	}
	return nil
}

// SetProject changes fields of a project. Its first test command starts the
// tests in the workflows that make changes, and without one they stop.
func SetProject(config Document, name string, changes []Change) error {
	project, err := entry(config, "projects", "project", name)
	if err != nil {
		return err
	}
	before := hasTests(project)
	if err := setFields(project, sectionType("projects"), "a project", changes); err != nil {
		return err
	}
	followTests(config, name, before, hasTests(project))
	return nil
}

// ReplaceProject gives a project another definition.
func ReplaceProject(config Document, name string, definition Document) error {
	project, err := entry(config, "projects", "project", name)
	if err != nil {
		return err
	}
	section(config, "projects")[name] = definition
	followTests(config, name, hasTests(project), hasTests(definition))
	return nil
}

func followTests(config Document, name string, before, now bool) {
	switch {
	case now && !before:
		startTests(config, name)
	case before && !now:
		stopTests(config, name)
	}
}

// RemoveProject takes a project out of the team. Its folder stays as it is.
func RemoveProject(config Document, name string) error {
	if _, err := entry(config, "projects", "project", name); err != nil {
		return err
	}
	var uses []string
	eachOf(config, "workflows", func(id string, workflow Document) {
		projects := stringsOf(workflow["projects"])
		needs := len(projects) == 1 && projects[0] == name
		eachStep(workflow["steps"], func(step Document) { needs = needs || text(step["project"]) == name })
		if needs {
			uses = append(uses, "the workflow "+id)
		}
	})
	eachOf(config, "triggers", func(id string, trigger Document) {
		if text(trigger["project"]) == name {
			uses = append(uses, "the trigger "+id)
		}
	})
	if len(uses) > 0 {
		return fmt.Errorf("the project %s is needed by %s: change or remove that first", name, strings.Join(uses, ", "))
	}
	stopTests(config, name)
	removeEntry(config, "projects", name)
	eachOf(config, "workflows", func(_ string, workflow Document) { removeText(workflow, "projects", name) })
	tools, _ := config["tools"].([]any)
	for _, item := range tools {
		if t, ok := item.(Document); ok && t["projects"] != nil {
			removeText(t, "projects", name)
			if len(Names(config, "projects")) == 1 {
				delete(t, "projects")
			}
		}
	}
	return nil
}

func hasTests(project Document) bool {
	check, _ := project["check"].(Document)
	return len(stringsOf(check["argv"])) > 0
}

// startTests makes the steps that change files run the tests of a project, in
// the workflows that did not run any.
func startTests(config Document, name string) {
	eachOf(config, "workflows", func(_ string, workflow Document) {
		if slices.Contains(stringsOf(workflow["projects"]), name) {
			runTests(config, workflow)
		}
	})
}

// runTests makes the steps of a workflow that change files run the tests, when
// none does.
func runTests(config, workflow Document) {
	runs := false
	eachStep(workflow["steps"], func(step Document) { runs = runs || step["type"] == any("check") || step["check"] == any(true) })
	if runs {
		return
	}
	eachStep(workflow["steps"], func(step Document) {
		if canEdit(config, step) {
			step["check"], step["max_fix_attempts"] = true, count(2)
		}
	})
}

// stopTests takes the tests out of the steps of the workflows where no other
// project has any.
func stopTests(config Document, name string) {
	eachOf(config, "workflows", func(_ string, workflow Document) {
		projects := stringsOf(workflow["projects"])
		others := slices.ContainsFunc(projects, func(id string) bool {
			other, err := entry(config, "projects", "project", id)
			return err == nil && id != name && hasTests(other)
		})
		if others || !slices.Contains(projects, name) {
			return
		}
		eachStep(workflow["steps"], func(step Document) {
			if step["check"] == any(true) {
				delete(step, "check")
				delete(step, "max_fix_attempts")
			}
		})
	})
}

// canEdit reports whether everyone who can take a step may change files.
func canEdit(config, step Document) bool {
	if step["type"] != any("agent") {
		return false
	}
	profiles := []string{text(step["profile"])}
	if role := text(step["role"]); role != "" {
		profiles = nil
		eachOf(config, "team", func(_ string, member Document) {
			if text(member["role"]) == role {
				profiles = append(profiles, text(member["profile"]))
			}
		})
	}
	return len(profiles) > 0 && !slices.ContainsFunc(profiles, func(id string) bool {
		profile, err := entry(config, "profiles", "profile", id)
		return err != nil || profile["access"] != any(manifest.AccessEdit) && profile["access"] != any(manifest.AccessEditAndRun)
	})
}
