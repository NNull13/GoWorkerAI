package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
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
	// Without a daemon there is nothing to tell about its disk.
	var disk string
	// Doctor of a named file runs without a client.
	if c != nil {
		if hub, err := c.Hub(ctx); err == nil && hub.Disk != nil {
			disk = hub.Disk.Message
		}
	}
	if outputOf(ctx).text {
		return doctorTable(ctx, deps, cfg, probes, disk)
	}
	if disk != "" {
		if err := printJSON(map[string]string{"warning": disk}); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Profiles)) {
		for _, profile := range perAdapter(cfg.Profiles[name]) {
			line, err := DoctorProfileRow(ctx, deps, cfg, name, profile, probes)
			if err != nil {
				return fmt.Errorf("profile %s: %w", name, err)
			}
			if err := printJSON(line); err != nil {
				return err
			}
		}
	}
	return nil
}

// doctorTable prints what doctor found as a table. A tool that does not answer
// is a line of it, so that one run shows everything there is to fix.
func doctorTable(ctx context.Context, deps Deps, cfg workflows.Catalog, probes map[string]AdapterProbe, disk string) error {
	var b strings.Builder
	var failed error
	warnings := make(map[string]bool)
	w := newTable(&b)
	_, _ = fmt.Fprintln(w, "PROFILE\tTOOL\tVERSION\tSIGN-IN\tFILES\tNETWORK")
	for _, name := range slices.Sorted(maps.Keys(cfg.Profiles)) {
		for _, profile := range perAdapter(cfg.Profiles[name]) {
			row, err := DoctorProfileRow(ctx, deps, cfg, name, profile, probes)
			if err != nil {
				failed = cmp.Or(failed, fmt.Errorf("profile %s: %w", name, err))
				_, _ = fmt.Fprintf(w, "%s\t%s\tnot ready: %s\t\t\t\n", cell(name), cell(profile.Adapter), clip(err.Error(), 2*maxCell))
				continue
			}
			if row["warning"] != "" {
				warnings[row["adapter"]+": "+row["warning"]] = true
			}
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", cell(name), cell(row["adapter"]), cell(row["version"]),
				dashEmpty(cell(row["auth"])), words(row["access"]), yesNo(profile.Network))
		}
	}
	_ = w.Flush()
	for _, warning := range slices.Sorted(maps.Keys(warnings)) {
		b.WriteString("warning: " + cell(warning) + "\n")
	}
	if disk != "" {
		b.WriteString("warning: " + disk + "\n")
	}
	if err := printText(b.String()); err != nil {
		return err
	}
	return failed
}

// perAdapter returns the profile once for each adapter that can run it.
func perAdapter(profile workflows.Profile) []workflows.Profile {
	var profiles []workflows.Profile
	for _, choice := range profile.Choices() {
		if !slices.ContainsFunc(profiles, func(p workflows.Profile) bool { return p.Adapter == choice.Adapter }) {
			profiles = append(profiles, profile.On(choice))
		}
	}
	return profiles
}

// loadDoctorCatalog reads the named file or the published configuration. Before
// the first publication, it reads the file of the current folder.
func loadDoctorCatalog(ctx context.Context, adapters manifest.Adapters, c *client.Client, args []string) (workflows.Catalog, error) {
	if len(args) == 1 {
		return manifest.Load(args[0], adapters)
	}
	active, err := c.GetConfig(ctx)
	if api, ok := errors.AsType[*client.APIError](err); isSocketDown(err) || ok && api.Code == codeNotFound {
		why, code := "no configuration is published yet", 3
		if !ok {
			why, code = "the daemon is not running", 5
		}
		if _, statErr := os.Stat(DefaultManifestName); statErr != nil {
			return workflows.Catalog{}, ExitError{Code: code, Message: why + "; write a configuration with goworker init, or name one: goworker doctor FILE"}
		}
		fmt.Fprintf(os.Stderr, "%s; checking %s\n", why, DefaultManifestName)
		return manifest.Load(DefaultManifestName, adapters)
	}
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
