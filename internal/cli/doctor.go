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
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

func doctor(ctx context.Context, deps Deps, c *client.Client, args []string) error {
	cfg, projectRows, err := loadDoctorCatalog(ctx, deps.Adapters, c, args)
	if err != nil {
		return err
	}
	if projectRows == nil {
		for _, project := range workspaces.DoctorProjects(ctx, cfg.Projects) {
			project.Status += "; checked as the doctor user; daemon access may differ"
			projectRows = append(projectRows, client.ProjectDoctor(project))
		}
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
		return doctorTable(ctx, deps, cfg, probes, disk, projectRows)
	}
	if disk != "" {
		if err := printJSON(map[string]string{"warning": disk}); err != nil {
			return err
		}
	}
	var failed error
	for _, name := range slices.Sorted(maps.Keys(cfg.Profiles)) {
		for _, profile := range perAdapter(cfg.Profiles[name]) {
			line, err := DoctorProfileRow(ctx, deps, cfg, name, profile, probes)
			if err != nil {
				failed = cmp.Or(failed, fmt.Errorf("profile %s: %w", name, err))
				line["error"] = err.Error()
			}
			if err := printJSON(line); err != nil {
				return err
			}
		}
	}
	for _, row := range projectRows {
		if err := printJSON(row); err != nil {
			return err
		}
	}
	return failed
}

// doctorTable prints what doctor found as a table. A tool that does not answer
// is a line of it, so that one run shows everything there is to fix.
func doctorTable(ctx context.Context, deps Deps, cfg workflows.Catalog, probes map[string]AdapterProbe, disk string, projectRows []client.ProjectDoctor) error {
	var b strings.Builder
	var failed error
	warnings := make(map[string]bool)
	w := newTable(&b)
	_, _ = fmt.Fprintln(w, "PROFILE\tTOOL\tVERSION\tSIGN-IN\tEFFORT\tFILES\tNETWORK")
	for _, name := range slices.Sorted(maps.Keys(cfg.Profiles)) {
		for _, profile := range perAdapter(cfg.Profiles[name]) {
			row, err := DoctorProfileRow(ctx, deps, cfg, name, profile, probes)
			if err != nil {
				failed = cmp.Or(failed, fmt.Errorf("profile %s: %w", name, err))
				_, _ = fmt.Fprintf(w, "%s\t%s\tnot ready: %s\t\t%s\t\t\n", cell(name), cell(profile.Adapter), clip(err.Error(), 2*maxCell), cell(row["effort"]))
				continue
			}
			if row["warning"] != "" {
				warnings[row["adapter"]+": "+row["warning"]] = true
			}
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", cell(name), cell(row["adapter"]), cell(row["version"]),
				dashEmpty(cell(row["auth"])), cell(row["effort"]), words(row["access"]), yesNo(profile.Network))
		}
	}
	_ = w.Flush()
	if len(projectRows) > 0 {
		b.WriteString("\n")
		projects := newTable(&b)
		_, _ = fmt.Fprintln(projects, "PROJECT\tFOLDER\tSTATUS")
		for _, row := range projectRows {
			_, _ = fmt.Fprintf(projects, "%s\t%s\t%s\n", cell(row.Project), cell(row.Folder), row.Status)
		}
		_ = projects.Flush()
	}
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
func loadDoctorCatalog(ctx context.Context, adapters manifest.Adapters, c *client.Client, args []string) (workflows.Catalog, []client.ProjectDoctor, error) {
	if len(args) == 1 {
		cfg, err := manifest.Load(args[0], adapters)
		return cfg, nil, err
	}
	active, err := c.DoctorConfig(ctx)
	if errors.Is(err, client.ErrNotOffered) {
		active.Revision, err = c.GetConfig(ctx)
	} else if err == nil && active.Projects == nil {
		return workflows.Catalog{}, nil, errors.New("daemon returned no project diagnostics")
	}
	if api, ok := errors.AsType[*client.APIError](err); isSocketDown(err) || ok && api.Code == codeNotFound {
		why, code := "no configuration is published yet", 3
		if !ok {
			why, code = "the daemon is not running", 5
		}
		if _, statErr := os.Stat(DefaultManifestName); statErr != nil {
			return workflows.Catalog{}, nil, ExitError{Code: code, Message: why + "; write a configuration with goworker init, or name one: goworker doctor FILE"}
		}
		fmt.Fprintf(os.Stderr, "%s; checking %s\n", why, DefaultManifestName)
		cfg, loadErr := manifest.Load(DefaultManifestName, adapters)
		return cfg, nil, loadErr
	}
	if err != nil {
		return workflows.Catalog{}, nil, err
	}
	cfg, parseErr := manifest.Parse(active.Revision.Data, adapters)
	return cfg, active.Projects, parseErr
}

// DoctorProfileRow renders one profile diagnostic row for goworker doctor. With an
// error, the row still has what the configuration says about the profile.
func DoctorProfileRow(ctx context.Context, deps Deps, cfg workflows.Catalog, name string, profile workflows.Profile, probes map[string]AdapterProbe) (map[string]string, error) {
	line := map[string]string{
		"profile": name, "adapter": profile.Adapter,
		"access": profile.Access, "network": strconv.FormatBool(profile.Network),
		"effort": cmp.Or(profile.Effort, "agent default"),
	}
	probe, ok := probes[profile.Adapter]
	if !ok {
		var err error
		probe, err = probeAdapter(ctx, deps, profile.Adapter, cfg.Executables[profile.Adapter])
		if err != nil {
			return line, err
		}
		probes[profile.Adapter] = probe
	}
	line["version"] = probe.Version
	if probe.Auth != "" {
		line["auth"] = probe.Auth
	}
	var flags []string
	if fn := deps.Flags[profile.Adapter]; fn != nil {
		var err error
		flags, err = fn(profile.Access, profile.Network)
		if err != nil {
			return line, err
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
