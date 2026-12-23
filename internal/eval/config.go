package eval

import (
	"encoding/json"
	"fmt"

	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
)

// scratchConfig returns the active configuration raw with the scratch project
// added under name. Every workflow may run only on that project and triggers
// are left out, so neither an agent that launches tasks nor a schedule can
// start work on a real project during an evaluation. With a profile, every
// agent step of workflow runs it in place of its own profile or team role.
func scratchConfig(raw json.RawMessage, name string, project manifest.Project, workflow, profile string) (json.RawMessage, error) {
	var config map[string]json.RawMessage
	if err := json.Unmarshal(raw, &config); err != nil {
		return nil, fmt.Errorf("decode the active configuration: %w", err)
	}
	delete(config, "triggers")
	projects := make(map[string]json.RawMessage)
	if data, ok := config["projects"]; ok {
		if err := json.Unmarshal(data, &projects); err != nil {
			return nil, fmt.Errorf("decode projects: %w", err)
		}
	}
	var flows map[string]map[string]json.RawMessage
	if err := json.Unmarshal(config["workflows"], &flows); err != nil {
		return nil, fmt.Errorf("decode workflows: %w", err)
	}
	var err error
	if projects[name], err = json.Marshal(project); err != nil {
		return nil, err
	}
	only, err := json.Marshal([]string{name})
	if err != nil {
		return nil, err
	}
	for _, flow := range flows {
		flow["projects"] = only
	}
	if profile != "" {
		if flows[workflow]["steps"], err = withProfile(flows[workflow]["steps"], profile); err != nil {
			return nil, err
		}
	}
	if config["projects"], err = json.Marshal(projects); err != nil {
		return nil, err
	}
	if config["workflows"], err = json.Marshal(flows); err != nil {
		return nil, err
	}
	return json.Marshal(config)
}

// withProfile returns steps with every agent step on profile.
func withProfile(raw json.RawMessage, profile string) (json.RawMessage, error) {
	var steps []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &steps); err != nil {
		return nil, fmt.Errorf("decode workflow steps: %w", err)
	}
	value, err := json.Marshal(profile)
	if err != nil {
		return nil, err
	}
	for _, step := range steps {
		var kind string
		if err := json.Unmarshal(step["type"], &kind); err != nil {
			return nil, fmt.Errorf("decode step type: %w", err)
		}
		if kind != manifest.StepAgent {
			continue
		}
		step["profile"] = value
		delete(step, "role")
		delete(step, "cross_provider")
	}
	return json.Marshal(steps)
}
