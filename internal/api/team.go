package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/client"
	"github.com/NNull13/GoWorkerAI/internal/hub"
	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
)

type teamConfigView struct {
	Tools []struct {
		Name string `json:"name"`
		Kind string `json:"kind"`
	} `json:"tools"`
	Profiles map[string]struct {
		Adapter       string   `json:"adapter"`
		Model         string   `json:"model"`
		Models        []string `json:"models"`
		ModelStrategy string   `json:"model_strategy"`
		Access        string   `json:"access"`
		Network       bool     `json:"network"`
		Tools         []string `json:"tools"`
		Skills        []string `json:"skills"`
	} `json:"profiles"`
	Team map[string]struct {
		Profile     string `json:"profile"`
		Role        string `json:"role"`
		Description string `json:"description"`
		MaxParallel *int   `json:"max_parallel"`
	} `json:"team"`
}

// agentTeamMember is the intentionally minimal payload returned to agents.
type agentTeamMember struct {
	Name        string `json:"name"`
	Role        string `json:"role"`
	Description string `json:"description"`
}

type agentTeamResponse struct {
	Members []agentTeamMember `json:"members"`
}

func (s *server) loadTeamConfig(ctx context.Context) (teamConfigView, bool, error) {
	if s.reader == nil {
		return teamConfigView{}, false, nil
	}
	rev, err := s.reader.Active(ctx)
	if errors.Is(err, storage.ErrNotFound) {
		return teamConfigView{}, false, nil
	}
	if err != nil {
		return teamConfigView{}, false, err
	}
	var cfg teamConfigView
	if err := json.Unmarshal(rev.Data, &cfg); err != nil {
		return teamConfigView{}, false, err
	}
	return cfg, true, nil
}

func (s *server) handleTeam(w http.ResponseWriter, r *http.Request) {
	cfg, ok, err := s.loadTeamConfig(r.Context())
	if err != nil {
		respond(w, nil, err)
		return
	}
	if !ok || len(cfg.Team) == 0 {
		writeJSON(w, http.StatusOK, client.TeamResponse{Members: []client.TeamMember{}})
		return
	}

	usageByProfile := map[string]client.TeamUsage{}
	if s.hub != nil {
		if report, err := s.hub.Usage(r.Context(), 7); err == nil {
			usageByProfile = sumTeamUsage(report)
		}
	}

	var load map[string]hub.MemberLoad
	if s.hub != nil {
		load = s.hub.MemberLoad()
	}

	mcpServers := make([]string, 0)
	for _, tool := range cfg.Tools {
		if tool.Kind == "mcp" && tool.Name != "" {
			mcpServers = append(mcpServers, tool.Name)
		}
	}

	names := make([]string, 0, len(cfg.Team))
	for name := range cfg.Team {
		names = append(names, name)
	}
	slices.Sort(names)

	members := make([]client.TeamMember, 0, len(names))
	for _, name := range names {
		m := cfg.Team[name]
		p := cfg.Profiles[m.Profile]
		if len(p.Models) > 0 {
			p.Model = p.Models[0]
		} else if p.Model != "" {
			p.Models = []string{p.Model}
		} else {
			p.Models = []string{}
		}
		if len(p.Models) > 1 && p.ModelStrategy == "" {
			p.ModelStrategy = workflows.ModelFallback
		}
		states := make([]client.ModelQuota, 0, len(p.Models))
		if s.hub != nil {
			states = s.hub.ModelStates(p.Adapter, p.Models)
		} else {
			for _, model := range p.Models {
				states = append(states, client.ModelQuota{Model: model, ProviderQuota: client.ProviderQuota{State: "available"}})
			}
		}
		grantedTools, grantedMCP := splitToolsAndMCP(p.Tools, mcpServers)
		skills := slices.Clone(p.Skills)
		if skills == nil {
			skills = []string{}
		}
		slices.Sort(skills)
		limit := 1
		if m.MaxParallel != nil {
			limit = *m.MaxParallel
		}
		running, queued := load[name].Running, load[name].Queued
		if running == nil {
			running = []string{}
		}
		if queued == nil {
			queued = []string{}
		}
		members = append(members, client.TeamMember{
			Name:          name,
			Role:          m.Role,
			Description:   m.Description,
			Profile:       m.Profile,
			Adapter:       p.Adapter,
			Model:         p.Model,
			Models:        p.Models,
			ModelStrategy: p.ModelStrategy,
			ModelState:    states,
			Access:        p.Access,
			Network:       p.Network,
			Tools:         grantedTools,
			MCP:           grantedMCP,
			Skills:        skills,
			Usage7d:       usageByProfile[m.Profile],
			MaxParallel:   limit,
			Running:       running,
			Queued:        queued,
		})
	}
	writeJSON(w, http.StatusOK, client.TeamResponse{Members: members})
}

func (s *server) handleAgentTeam(w http.ResponseWriter, r *http.Request, _ hub.AgentSession) {
	cfg, ok, err := s.loadTeamConfig(r.Context())
	if err != nil {
		respond(w, nil, err)
		return
	}
	if !ok || len(cfg.Team) == 0 {
		writeJSON(w, http.StatusOK, agentTeamResponse{Members: []agentTeamMember{}})
		return
	}
	names := make([]string, 0, len(cfg.Team))
	for name := range cfg.Team {
		names = append(names, name)
	}
	slices.Sort(names)

	members := make([]agentTeamMember, 0, len(names))
	for _, name := range names {
		m := cfg.Team[name]
		members = append(members, agentTeamMember{
			Name:        name,
			Role:        m.Role,
			Description: m.Description,
		})
	}
	writeJSON(w, http.StatusOK, agentTeamResponse{Members: members})
}

func splitToolsAndMCP(grants, mcpServers []string) (toolNames, mcpNames []string) {
	toolNames = []string{}
	mcpSeen := map[string]bool{}
	for _, grant := range grants {
		matchedServer := ""
		for _, server := range mcpServers {
			if grant == server || grant == server+".*" || strings.HasPrefix(grant, server+".") {
				matchedServer = server
				break
			}
		}
		if matchedServer != "" {
			mcpSeen[matchedServer] = true
			continue
		}
		toolNames = append(toolNames, grant)
	}
	mcpNames = make([]string, 0, len(mcpSeen))
	for server := range mcpSeen {
		mcpNames = append(mcpNames, server)
	}
	slices.Sort(toolNames)
	slices.Sort(mcpNames)
	return toolNames, mcpNames
}

func sumTeamUsage(report hub.UsageReport) map[string]client.TeamUsage {
	out := map[string]client.TeamUsage{}
	for _, a := range report.Attempts {
		cur := out[a.Profile]
		cur.TokensIn = addNullable(cur.TokensIn, a.TokensIn)
		cur.TokensOut = addNullable(cur.TokensOut, a.TokensOut)
		cur.CostMicroUSD = addNullable(cur.CostMicroUSD, a.CostMicroUSD)
		out[a.Profile] = cur
	}
	return out
}

func addNullable(total, value *int64) *int64 {
	if value == nil {
		return total
	}
	if total == nil {
		v := *value
		return &v
	}
	v := *total + *value
	return &v
}
