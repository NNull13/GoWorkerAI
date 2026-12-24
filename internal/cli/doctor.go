package cli

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func doctor(ctx context.Context, deps Deps, c *client.Client, args []string) error {
	cfg, err := loadDoctorCatalog(ctx, deps.Adapters, c, args)
	if err != nil {
		return err
	}
	probes := make(map[string]AdapterProbe, len(cfg.Profiles))
	for _, name := range slices.Sorted(maps.Keys(cfg.Profiles)) {
		line, err := DoctorProfileRow(ctx, deps, cfg, name, cfg.Profiles[name], probes)
		if err != nil {
			return fmt.Errorf("profile %s: %w", name, err)
		}
		if err := printJSON(line); err != nil {
			return err
		}
	}
	return nil
}

func loadDoctorCatalog(ctx context.Context, adapters manifest.Adapters, c *client.Client, args []string) (workflows.Catalog, error) {
	if len(args) == 1 {
		return manifest.Load(args[0], adapters)
	}
	active, err := c.GetConfig(ctx)
	if err != nil {
		return workflows.Catalog{}, err
	}
	return manifest.Parse(active.Data, adapters)
}

// DoctorProfileRow renders one profile diagnostic row for goworker doctor.
func DoctorProfileRow(ctx context.Context, deps Deps, cfg workflows.Catalog, name string, profile workflows.Profile, probes map[string]AdapterProbe) (map[string]string, error) {
	probe, ok := probes[profile.Adapter]
	if !ok {
		var err error
		probe, err = probeAdapter(ctx, deps, profile.Adapter, cfg.Executables[profile.Adapter])
		if err != nil {
			return nil, err
		}
		probes[profile.Adapter] = probe
	}
	line := map[string]string{
		"profile": name, "adapter": profile.Adapter, "version": probe.Version,
		"access": profile.Access, "network": strconv.FormatBool(profile.Network),
	}
	if probe.Auth != "" {
		line["auth"] = probe.Auth
	}
	var flags []string
	if fn := deps.Flags[profile.Adapter]; fn != nil {
		var err error
		flags, err = fn(profile.Access, profile.Network)
		if err != nil {
			return nil, err
		}
	}
	if warning := deps.Warnings[profile.Adapter]; warning != "" {
		line["warning"] = warning
	}
	line["flags"] = strings.Join(flags, " ")
	return line, nil
}

// AdapterProbe is what doctor found out about an adapter. Its profiles share it.
type AdapterProbe struct {
	Version string
	Auth    string
}

func probeAdapter(ctx context.Context, deps Deps, adapter, executable string) (AdapterProbe, error) {
	probe := AdapterProbe{Version: "built-in"}
	if entry, ok := deps.Registry.Lookup(adapter); ok && entry.Version != nil {
		version, err := entry.Version(ctx, executable)
		if err != nil {
			return AdapterProbe{}, err
		}
		probe.Version = version
	}
	if fn := deps.Auth[adapter]; fn != nil {
		probe.Auth = fn(ctx, executable)
	}
	return probe, nil
}
