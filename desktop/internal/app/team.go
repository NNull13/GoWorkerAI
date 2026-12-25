package app

import (
	"slices"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

type teamMemberView struct {
	Name        string `json:"name"`
	Role        string `json:"role"`
	Description string `json:"description"`
	Profile     string `json:"profile"`
	Adapter     string `json:"adapter"`
	Model       string `json:"model"`
	// Alternates and AdapterStrategy say which other providers share the work.
	Alternates      []client.TeamAlternate `json:"alternates,omitempty"`
	AdapterStrategy string                 `json:"adapter_strategy,omitempty"`
	Access          string                 `json:"access"`
	Network         bool                   `json:"network"`
	Tools           []string               `json:"tools"`
	MCP             []string               `json:"mcp"`
	Skills          []string               `json:"skills"`
	Usage7d         client.TeamUsage       `json:"usage_7d"`
	// MaxParallel, Running and Queued are the member's role-step load, so a
	// card can say what the member works on and what waits for it.
	MaxParallel int      `json:"max_parallel"`
	Running     []string `json:"running"`
	Queued      []string `json:"queued"`
}

type teamView struct {
	Members []teamMemberView `json:"members"`
}

func viewTeam(resp client.TeamResponse) teamView {
	members := make([]teamMemberView, 0, len(resp.Members))
	for _, m := range resp.Members {
		tools := slices.Clone(m.Tools)
		if tools == nil {
			tools = []string{}
		}
		mcp := slices.Clone(m.MCP)
		if mcp == nil {
			mcp = []string{}
		}
		skills := slices.Clone(m.Skills)
		if skills == nil {
			skills = []string{}
		}
		running := slices.Clone(m.Running)
		if running == nil {
			running = []string{}
		}
		queued := slices.Clone(m.Queued)
		if queued == nil {
			queued = []string{}
		}
		members = append(members, teamMemberView{
			Name:            m.Name,
			Role:            m.Role,
			Description:     m.Description,
			Profile:         m.Profile,
			Adapter:         m.Adapter,
			Model:           m.Model,
			Alternates:      m.Alternates,
			AdapterStrategy: m.AdapterStrategy,
			Access:          m.Access,
			Network:         m.Network,
			Tools:           tools,
			MCP:             mcp,
			Skills:          skills,
			Usage7d:         m.Usage7d,
			MaxParallel:     m.MaxParallel,
			Running:         running,
			Queued:          queued,
		})
	}
	return teamView{Members: members}
}
