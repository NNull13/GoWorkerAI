package hub

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/skills"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

type mcpCaptureAgent struct{ step agents.Step }

func (a *mcpCaptureAgent) Run(_ context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
	a.step = step
	return agents.Result{}, errors.New("stop after capture")
}

func TestExecuteStepDirectMCPGrants(t *testing.T) {
	t.Setenv("GOWORKER_TEST_MCP_SOURCE", "secret-value")
	for _, grant := range []string{"direct", "direct.*", "direct.read"} {
		t.Run(grant, func(t *testing.T) {
			capture := &mcpCaptureAgent{}
			h := New(Deps{Store: openTestStore(t), NewAgent: func(string, agents.Options) (agents.Agent, error) { return capture, nil }})
			cfg := workflows.Catalog{Profiles: map[string]workflows.Profile{"p": {Adapter: "fake", Tools: []string{grant, "broker"}}}, Tools: []workflows.Tool{
				{Name: "direct", Kind: "mcp", Mode: "direct", Command: "/bin/server", Args: []string{"arg"}, Env: map[string]string{"TOKEN": "env:GOWORKER_TEST_MCP_SOURCE"}, Expose: []string{"read"}},
				{Name: "ungranted", Kind: "mcp", Mode: "direct", Command: "/bin/other"},
				{Name: "broker", Kind: "mcp", Mode: "brokered", Command: "/bin/broker"},
			}}
			stream := &stepOutput{attempt: &attemptOutput{hub: h}}
			_, err := runAgentStep(t, h, cfg, workflows.Step{ID: "step", Kind: workflows.StepAgent, Profile: "p"}, stream)
			if err == nil {
				t.Fatal("expected capture error")
			}
			want := []agents.MCPServer{{Name: "direct", Command: "/bin/server", Args: []string{"arg"}, Env: []string{"TOKEN=secret-value"}}}
			if !reflect.DeepEqual(capture.step.MCPServers, want) {
				t.Fatalf("servers = %#v, want %#v", capture.step.MCPServers, want)
			}
		})
	}
}

func TestExecuteStepDirectMCPMissingEnvironment(t *testing.T) {
	const source = "GOWORKER_TEST_MCP_MISSING_SOURCE"
	t.Setenv(source, "temporary")
	if err := os.Unsetenv(source); err != nil {
		t.Fatal(err)
	}
	cfg := workflows.Catalog{Profiles: map[string]workflows.Profile{"p": {Tools: []string{"direct"}}}, Tools: []workflows.Tool{{Name: "direct", Kind: "mcp", Mode: "direct", Env: map[string]string{"TOKEN": "env:" + source}}}}
	h := New(Deps{})
	_, err := runAgentStep(t, h, cfg, workflows.Step{ID: "step", Kind: workflows.StepAgent, Profile: "p"}, &stepOutput{attempt: &attemptOutput{}})
	if err == nil || !strings.Contains(err.Error(), source) || strings.Contains(err.Error(), "temporary") {
		t.Fatalf("error = %v", err)
	}
}

func TestExecuteStepSkillsResolution(t *testing.T) {
	for _, withSkill := range []bool{false, true} {
		capture := &mcpCaptureAgent{}
		h := New(Deps{Store: openTestStore(t), NewAgent: func(string, agents.Options) (agents.Agent, error) { return capture, nil }})
		profile := workflows.Profile{Adapter: "fake"}
		if withSkill {
			profile.Skills = []skills.Skill{{Name: "review"}}
		}
		cfg := workflows.Catalog{Profiles: map[string]workflows.Profile{"p": profile}}
		_, _ = runAgentStep(t, h, cfg, workflows.Step{ID: "step", Kind: workflows.StepAgent, Profile: "p"}, &stepOutput{attempt: &attemptOutput{hub: h}})
		if !reflect.DeepEqual(capture.step.Skills, profile.Skills) {
			t.Fatalf("skills: %#v", capture.step.Skills)
		}
	}
}
