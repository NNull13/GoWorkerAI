package app

import (
	"slices"
	"strconv"

	"github.com/NNull13/GoWorkerAI/client"
)

type teamMemberView struct {
	Name        string           `json:"name"`
	Role        string           `json:"role"`
	Description string           `json:"description"`
	Profile     string           `json:"profile"`
	Adapter     string           `json:"adapter"`
	Model       string           `json:"model"`
	Access      string           `json:"access"`
	Network     bool             `json:"network"`
	Tools       []string         `json:"tools"`
	MCP         []string         `json:"mcp"`
	Skills      []string         `json:"skills"`
	Tokens7d    string           `json:"tokens_7d"`
	Usage7d     client.TeamUsage `json:"usage_7d"`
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
			Name:        m.Name,
			Role:        m.Role,
			Description: m.Description,
			Profile:     m.Profile,
			Adapter:     m.Adapter,
			Model:       m.Model,
			Access:      m.Access,
			Network:     m.Network,
			Tools:       tools,
			MCP:         mcp,
			Skills:      skills,
			Tokens7d:    formatTeamTokens(m.Usage7d),
			Usage7d:     m.Usage7d,
			MaxParallel: m.MaxParallel,
			Running:     running,
			Queued:      queued,
		})
	}
	return teamView{Members: members}
}

func formatTeamTokens(u client.TeamUsage) string {
	if u.TokensIn == nil && u.TokensOut == nil {
		return "-"
	}
	in := "-"
	if u.TokensIn != nil {
		in = strconv.FormatInt(*u.TokensIn, 10)
	}
	out := "-"
	if u.TokensOut != nil {
		out = strconv.FormatInt(*u.TokensOut, 10)
	}
	return in + "/" + out
}
