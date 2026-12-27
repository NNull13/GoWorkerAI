package intake

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// refusedTarget says why req names no workflow that may run in its project.
// Only the operator, whose Source is empty, may read the names of the
// catalog; every other caller gets one text that does not tell a missing
// workflow from a missing project.
func refusedTarget(cfg workflows.Catalog, req storage.Request) error {
	if req.Source != "" {
		return errors.New("workflow or allowed project not found")
	}
	if len(cfg.Projects) == 0 {
		return errors.New("connect a project before submitting a task")
	}
	workflow, ok := cfg.Workflows[req.Workflow]
	if !ok {
		return fmt.Errorf("unknown workflow %q; workflows: %s", req.Workflow, nameList(slices.Collect(maps.Keys(cfg.Workflows))))
	}
	if _, ok := cfg.Projects[req.Project]; !ok {
		return fmt.Errorf("unknown project %q; projects: %s", req.Project, nameList(slices.Collect(maps.Keys(cfg.Projects))))
	}
	return fmt.Errorf("workflow %q is not allowed in project %q; projects it allows: %s", req.Workflow, req.Project, nameList(workflow.Projects))
}

// maxListedNames is how many names a refusal lists before it counts the rest.
const maxListedNames = 10

// nameList sorts names and writes the first maxListedNames, then how many more.
func nameList(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	sorted := slices.Sorted(slices.Values(names))
	if len(sorted) <= maxListedNames {
		return strings.Join(sorted, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(sorted[:maxListedNames], ", "), len(sorted)-maxListedNames)
}
