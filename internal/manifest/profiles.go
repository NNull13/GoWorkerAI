package manifest

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func (c configDTO) validateProfiles(errs *Errors, adapters Adapters) {
	checkEntries(errs, "profiles", len(c.Profiles))
	for _, id := range sortedKeys(c.Profiles) {
		path := joinPath("profiles", id)
		checkID(errs, path, id)
		c.Profiles[id].validate(errs, path, adapters)
		c.validateCodexServers(errs, path, c.Profiles[id])
		seenSkills := map[string]bool{}
		for i, name := range c.Profiles[id].Skills {
			skillPath := indexPath(joinPath(path, "skills"), i)
			if _, ok := c.Skills[name]; !ok {
				errs.add(CodeInvalidValue, skillPath, "unknown skill %q", name)
			} else if seenSkills[name] {
				errs.add(CodeInvalidValue, skillPath, "skill %q is listed more than once", name)
			}
			seenSkills[name] = true
		}
		for i, grant := range c.Profiles[id].Tools {
			if !c.hasGrant(grant) {
				errs.add(CodeInvalidValue, indexPath(joinPath(path, "tools"), i), "unknown tool grant %q", grant)
			}
		}
	}
}

func (p Profile) validate(errs *Errors, path string, adapters Adapters) {
	adapterPath := joinPath(path, "adapter")
	adapter, knownAdapter := adapters.lookup(p.Adapter)
	switch {
	case p.Adapter == "":
		errs.add(CodeRequired, adapterPath, "adapter is required")
	case !knownAdapter:
		if len(adapters) == 0 {
			errs.add(CodeUnknownAdapter, adapterPath, "unknown adapter %q: no adapters are configured", p.Adapter)
			break
		}
		errs.add(CodeUnknownAdapter, adapterPath, "unknown adapter %q, want one of %s", p.Adapter, adapters.names())
	}
	p.validateModels(errs, path, adapter)
	p.validateAlternates(errs, path, adapters)
	if p.Effort != "" && !slices.Contains(workflows.Efforts, p.Effort) {
		errs.add(CodeInvalidValue, joinPath(path, "effort"), "unknown effort %q, want one of %s; leave it out to use the agent's own",
			p.Effort, strings.Join(workflows.Efforts, ", "))
	}

	if p.Instructions != "" && p.InstructionsFile != "" {
		errs.add(CodeConflict, path, "instructions and instructions_file are mutually exclusive")
	}
	checkText(errs, joinPath(path, "instructions"), p.Instructions, MaxInstructionsBytes, false)
	if p.InstructionsFile != "" && !filepath.IsLocal(p.InstructionsFile) {
		errs.add(CodeInvalidPath, joinPath(path, "instructions_file"),
			"instructions_file %q must be a relative path inside the manifest directory", p.InstructionsFile)
	}

	checkDuration(errs, joinPath(path, "timeout"), p.Timeout, MaxRunTimeout)
	if p.MaxContinues != nil {
		if *p.MaxContinues < 0 || *p.MaxContinues > 4 {
			errs.add(CodeInvalidValue, joinPath(path, "max_continues"), "must be between 0 and 4")
		}
	}
	if p.MaxTurns != nil {
		if *p.MaxTurns < 1 || *p.MaxTurns > 500 {
			errs.add(CodeInvalidValue, joinPath(path, "max_turns"), "must be between 1 and 500")
		}
	}
	if p.MaxOutputBytes != nil && (*p.MaxOutputBytes < MinOutputBytes || *p.MaxOutputBytes > MaxOutputBytes) {
		errs.add(CodeInvalidValue, joinPath(path, "max_output_bytes"), "must be between %d and %d", MinOutputBytes, MaxOutputBytes)
	}

	if p.Isolation != IsolationNone {
		errs.add(CodeUnsupported, joinPath(path, "isolation"),
			"isolation %q is not supported; only %q is available", p.Isolation, IsolationNone)
	}

	nativePath := joinPath(path, "native")
	if p.Native.Shell != "" {
		errs.add(CodeUnsupported, joinPath(nativePath, "shell"),
			"native.shell was replaced by access (read_only, edit or edit_and_run) and network; remove native.shell")
	}
	if !p.knownAccess() {
		errs.add(CodeInvalidValue, joinPath(path, "access"), "unknown access %q, want %q, %q or %q",
			p.Access, AccessReadOnly, AccessEdit, AccessEditAndRun)
	}
	for _, name := range slices.Compact(slices.Sorted(slices.Values(p.adapters()))) {
		if adapter, ok := adapters.lookup(name); ok {
			p.validateSupport(errs, path, name, adapter)
		}
	}
	if len(p.Native.MCP) > 0 {
		errs.add(CodeUnsupported, joinPath(nativePath, "mcp"), "native MCP servers are not supported yet")
	}
}

func (p Profile) knownAccess() bool {
	return p.Access == AccessReadOnly || p.Access == AccessEdit || p.Access == AccessEditAndRun
}

// validateSupport checks that an adapter of the profile can do what it asks.
func (p Profile) validateSupport(errs *Errors, path, name string, adapter Adapter) {
	if n := p.MaxContinues; n != nil && *n > 0 && *n <= 4 && !adapter.StepContinuation {
		errs.add(CodeUnsupported, joinPath(path, "max_continues"), "adapter %q cannot continue steps", name)
	}
	if n := p.MaxTurns; n != nil && *n >= 1 && *n <= 500 && !adapter.MaxTurns {
		errs.add(CodeUnsupported, joinPath(path, "max_turns"), "adapter %q cannot enforce a turn limit", name)
	}
	switch {
	case !p.knownAccess() || adapter.allows(workflows.Policy{Access: p.Access, Network: p.Network}):
	case adapter.allowsAccess(p.Access):
		errs.add(CodeUnsupported, joinPath(path, "network"),
			"adapter %q cannot enforce access %q with network %t; it supports: %s", name, p.Access, p.Network, adapter.policyList())
	default:
		errs.add(CodeUnsupported, joinPath(path, "access"),
			"adapter %q cannot enforce access %q; it supports: %s", name, p.Access, adapter.policyList())
	}
}

func (p Profile) validateAlternates(errs *Errors, path string, adapters Adapters) {
	alternatesPath := joinPath(path, "alternates")
	switch {
	case p.Alternates != nil && len(p.Alternates) == 0:
		errs.add(CodeInvalidValue, alternatesPath, "alternates must contain at least one entry")
	case len(p.Alternates) > MaxAlternates:
		errs.add(CodeTooLarge, alternatesPath, "alternates must contain at most %d entries", MaxAlternates)
	}
	if len(p.Alternates) > 0 && p.Models != nil {
		errs.add(CodeConflict, path, "models and alternates are mutually exclusive; name one model for each adapter")
	}
	first := Alternate{Adapter: p.Adapter}
	if p.Model != nil {
		first.Model = *p.Model
	}
	seen := map[Alternate]bool{first: true}
	for i, alternate := range p.Alternates {
		entry := indexPath(alternatesPath, i)
		adapter, known := adapters.lookup(alternate.Adapter)
		switch {
		case alternate.Adapter == "":
			errs.add(CodeRequired, joinPath(entry, "adapter"), "adapter is required")
		case !known:
			errs.add(CodeUnknownAdapter, joinPath(entry, "adapter"), "unknown adapter %q, want one of %s", alternate.Adapter, adapters.names())
		case seen[alternate]:
			errs.add(CodeConflict, entry, "adapter %q with model %q is listed more than once", alternate.Adapter, alternate.Model)
		}
		seen[alternate] = true
		before := len(*errs)
		checkText(errs, joinPath(entry, "model"), alternate.Model, MaxModelBytes, true)
		if len(*errs) == before && alternate.Model != "" && adapter.ValidModel != nil && !adapter.ValidModel(alternate.Model) {
			errs.add(CodeInvalidValue, joinPath(entry, "model"), "adapter %q does not accept model %q", alternate.Adapter, alternate.Model)
		}
	}
	if p.AdapterStrategy == "" {
		return
	}
	switch {
	case p.AdapterStrategy != workflows.ModelFallback && p.AdapterStrategy != workflows.ModelRotate:
		errs.add(CodeInvalidValue, joinPath(path, "adapter_strategy"), "adapter_strategy must be fallback or rotate")
	case len(p.Alternates) == 0:
		errs.add(CodeInvalidValue, joinPath(path, "adapter_strategy"), "adapter_strategy requires alternates")
	}
}

func (p Profile) validateModels(errs *Errors, path string, adapter Adapter) {
	modelsPath := joinPath(path, "models")
	if p.Model != nil {
		before := len(*errs)
		checkText(errs, joinPath(path, "model"), *p.Model, MaxModelBytes, true)
		if len(*errs) == before && *p.Model != "" && adapter.ValidModel != nil && !adapter.ValidModel(*p.Model) {
			errs.add(CodeInvalidValue, joinPath(path, "model"), "adapter %q does not accept model %q", p.Adapter, *p.Model)
		}
		if p.Models != nil {
			errs.add(CodeConflict, path, "model and models are mutually exclusive")
		}
	}
	switch {
	case p.Models != nil && len(p.Models) == 0:
		errs.add(CodeInvalidValue, modelsPath, "models must contain at least one entry")
	case len(p.Models) > MaxModels:
		errs.add(CodeTooLarge, modelsPath, "models must contain at most %d entries", MaxModels)
	}
	seen := make(map[string]bool)
	for i, model := range p.Models {
		entry := indexPath(modelsPath, i)
		switch {
		case strings.TrimSpace(model) == "":
			errs.add(CodeInvalidValue, entry, "model must not be empty")
		case seen[model]:
			errs.add(CodeConflict, entry, "duplicate model %q", model)
		default:
			before := len(*errs)
			checkText(errs, entry, model, MaxModelBytes, true)
			if len(*errs) == before && adapter.ValidModel != nil && !adapter.ValidModel(model) {
				errs.add(CodeInvalidValue, entry, "adapter %q does not accept model %q", p.Adapter, model)
			}
		}
		seen[model] = true
	}
	if p.ModelStrategy != "" {
		strategyPath := joinPath(path, "model_strategy")
		switch {
		case p.ModelStrategy != workflows.ModelFallback && p.ModelStrategy != workflows.ModelRotate:
			errs.add(CodeInvalidValue, strategyPath, "model_strategy must be fallback or rotate")
		case len(p.Models) < 2:
			errs.add(CodeInvalidValue, strategyPath, "model_strategy requires at least two models")
		}
	}
}

func accessOrDefault(a string) string {
	if a == "" {
		return AccessReadOnly
	}
	return a
}

// validateCodexServers rejects direct MCP servers with an environment on a
// Codex profile, because Codex cannot pass it.
func (c configDTO) validateCodexServers(errs *Errors, path string, p Profile) {
	if !slices.Contains(p.adapters(), "codex") {
		return
	}
	for _, server := range c.Tools {
		if server.Kind == "mcp" && server.Mode == "direct" && len(server.Env) > 0 && workflows.GrantsServer(p.Tools, server.Name, server.Expose) {
			errs.add(CodeUnsupported, joinPath(path, "tools"), "direct MCP server %s declares env, which Codex does not support", server.Name)
		}
	}
}
