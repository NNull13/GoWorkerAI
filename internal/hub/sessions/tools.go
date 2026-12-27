package sessions

import (
	"context"
	"log"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// AgentTool describes a tool granted to an agent profile.
type AgentTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"input_schema,omitempty"`
}

// AgentHelpInfo summarizes the calling agent's identity, tools, and CLI commands.
type AgentHelpInfo struct {
	Member   string      `json:"member"`
	TaskID   string      `json:"task_id"`
	Tools    []AgentTool `json:"tools"`
	Commands []string    `json:"commands"`
}

// AgentHelp returns the caller's profile, granted tool summaries, and available agent commands.
func (h *Sessions) AgentHelp(session AgentSession) (AgentHelpInfo, error) {
	granted, err := h.AgentTools(session, "")
	if err != nil {
		return AgentHelpInfo{}, err
	}
	summaries := make([]AgentTool, len(granted))
	for i, t := range granted {
		summaries[i] = AgentTool{Name: t.Name, Description: t.Description}
	}
	return AgentHelpInfo{
		Member: session.Profile,
		TaskID: session.TaskID,
		Tools:  summaries,
		Commands: []string{
			"help",
			"tools [query]",
			"describe <tool>",
			"call <tool> --json <json|->",
			"task submit --workflow W --inputs <json|-> [--project P] [--base TASK] [--acceptance TEXT]",
			"task status <id>",
			"note <text|->",
			"mcp",
			"team",
		},
	}, nil
}

// AgentTools lists tools granted to session.Profile in the active attempt's revision,
// excluding direct MCP servers handled by the agent CLI.
func (h *Sessions) AgentTools(session AgentSession, query string) ([]AgentTool, error) {
	catalog, err := h.activeSessionCatalog(session)
	if err != nil {
		return nil, err
	}
	grants := catalog.Profiles[session.Profile].Tools
	needle := strings.ToLower(strings.TrimSpace(query))
	out := []AgentTool{}
	for _, def := range catalog.Tools {
		if def.Kind == "mcp" && def.Mode == "direct" {
			continue
		}
		if def.Kind == "mcp" && len(def.Expose) > 0 {
			for _, exposed := range def.Expose {
				name := def.Name + "." + exposed
				if !mcpToolGranted(grants, def.Name, name) {
					continue
				}
				if needle != "" && !strings.Contains(strings.ToLower(name), needle) {
					continue
				}
				out = append(out, AgentTool{Name: name, InputSchema: def.InputSchema})
			}
			continue
		}
		if !slices.Contains(grants, def.Name) {
			continue
		}
		if needle != "" && !strings.Contains(strings.ToLower(def.Name), needle) {
			continue
		}
		out = append(out, AgentTool{Name: def.Name, Description: toolDescription(def), InputSchema: def.InputSchema})
	}
	return out, nil
}

// toolDescription says what a tool does when its name and schema do not.
func toolDescription(def workflows.Tool) string {
	switch def.Kind {
	case "mail":
		return "Sends a plain text mail from " + def.Address + ". It may only go to: " + strings.Join(def.Recipients, ", ")
	case "webhook":
		return def.Description + "\nIt sends body to a webhook: a JSON object or list as it is, and any other text as {\"text\": body}."
	default:
		return def.Description
	}
}

// AgentDescribeTool returns metadata and input schema for a single granted tool.
// The server of an MCP tool describes it.
func (h *Sessions) AgentDescribeTool(ctx context.Context, session AgentSession, name string) (AgentTool, error) {
	granted, err := h.AgentTools(session, "")
	if err != nil {
		return AgentTool{}, err
	}
	i := slices.IndexFunc(granted, func(t AgentTool) bool { return t.Name == name })
	if i < 0 {
		return AgentTool{}, tools.ErrNotGranted
	}
	ctx, active, release, err := h.agentOperation(ctx, session)
	if err != nil {
		return AgentTool{}, err
	}
	defer release()
	for _, def := range active.catalog.Tools {
		tool, ok := strings.CutPrefix(name, def.Name+".")
		if !ok || def.Kind != "mcp" || !slices.Contains(def.Expose, tool) || active.broker == nil {
			continue
		}
		infos, err := active.broker.Describe(ctx, session.TaskID, def)
		if err != nil {
			// The agent can still call it, and the call says what fails.
			log.Printf("describe the tools of %s: %v", def.Name, err)
			break
		}
		for _, info := range infos {
			if info.Name == tool {
				granted[i].Description = info.Description
				granted[i].InputSchema = info.InputSchema
			}
		}
	}
	return granted[i], nil
}

func mcpToolGranted(grants []string, serverName, fullName string) bool {
	return slices.Contains(grants, fullName) || slices.Contains(grants, serverName) || slices.Contains(grants, serverName+".*")
}
