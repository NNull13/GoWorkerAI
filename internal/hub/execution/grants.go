package execution

import (
	"cmp"
	"fmt"
	"log"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// grantedTools names the connections of the profile, so that an agent knows of
// them without asking.
func (s *StepRun) grantedTools(profile workflows.Profile) string {
	var names []string
	for _, tool := range s.Cfg.Tools {
		if (tool.Kind == "mail" || tool.Kind == "mcp" && tool.Mode != "direct") && workflows.GrantsServer(profile.Tools, tool.Name, tool.Expose) {
			names = append(names, tool.Name)
		}
	}
	var tools []string
	for _, tool := range s.Cfg.Tools {
		if (tool.Kind == "code" || tool.Kind == "webhook") && slices.Contains(profile.Tools, tool.Name) {
			tools = append(tools, "\n- "+tool.Name+": "+strings.Join(strings.Fields(tool.Description), " "))
		}
	}
	words := ""
	if len(tools) > 0 {
		words = "\nYou were given these tools:" + strings.Join(tools, "")
	}
	if len(names) == 0 {
		return words
	}
	return words + "\nBesides those, you were given these connections: " + strings.Join(names, ", ") + ". Describe their tools before you use them."
}

// launchedWorkflows names the workflows that the step may launch and what each
// one asks for, so that the agent does not have to guess.
func (s *StepRun) launchedWorkflows() string {
	grant, ok := s.Cfg.SubmitGrant(s.Step.Profile)
	if !ok {
		return ""
	}
	launch := make([]string, 0, len(grant.Workflows))
	for _, id := range grant.Workflows {
		var inputs []string
		for _, input := range s.Cfg.Workflows[id].Inputs {
			word := input.Name + " (" + string(input.Type)
			if input.Required {
				word += ", required"
			}
			inputs = append(inputs, word+")")
		}
		launch = append(launch, "\n- "+id+": "+cmp.Or(strings.Join(inputs, ", "), "none"))
	}
	return "\nWith task.submit you can launch these workflows, with these inputs:" + strings.Join(launch, "")
}

// reachedProjects names the other projects where the step may launch tasks. Its
// workspace has the files of its own project only.
func (s *StepRun) reachedProjects() string {
	grant, ok := s.Cfg.SubmitGrant(s.Step.Profile)
	others := slices.DeleteFunc(slices.Clone(grant.Projects), func(id string) bool { return id == s.task.Project })
	if !ok || len(others) == 0 {
		return ""
	}
	return fmt.Sprintf("\nYou work in project %s and see only its files. You can also launch tasks in these projects of the team: %s. "+
		"Name the one you want as \"project\" next to \"workflow\" in task.submit; without it the task runs in %s. "+
		"One task works in one project, so split a change that needs several, and tell each task what the others provide or expect. "+
		"A base_task has to be of the same project.", s.task.Project, strings.Join(others, ", "), s.task.Project)
}

// mcpServers returns the direct MCP servers that the profile was granted.
func (s *StepRun) mcpServers(profile workflows.Profile) ([]agents.MCPServer, error) {
	var servers []agents.MCPServer
	for _, tool := range s.Cfg.Tools {
		if tool.Kind != "mcp" || tool.Mode != "direct" || !workflows.GrantsServer(profile.Tools, tool.Name, tool.Expose) {
			continue
		}
		env, withheld, err := process.ResolveEnv(tool.Env, s.Runner.Access.Secret)
		if err != nil {
			return nil, fmt.Errorf("direct MCP server %s: %w", tool.Name, err)
		}
		if len(withheld) > 0 {
			log.Printf("task %s: direct MCP server %s: withheld reserved environment %s", s.task.ID, tool.Name, strings.Join(withheld, ", "))
		}
		servers = append(servers, agents.MCPServer{Name: tool.Name, Command: tool.Command, Args: tool.Args, Env: env})
	}
	return servers, nil
}
