package manifest

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Load reads the trusted operator manifest at path and returns its
// normalized workflow catalog with instructions embedded.
//
// The format follows the file extension: .yaml and .yml are YAML, .json is
// JSON. Decoding is strict as described in the package documentation, and
// the read is bounded by MaxManifestBytes.
//
// A profile's instructions_file is resolved relative to the manifest
// directory, after resolving symbolic links in that directory's path, and
// every symbolic link it traverses must stay inside that directory. Its
// content, bounded by MaxInstructionsBytes, becomes the profile instructions
// in the catalog.
func Load(path string, adapters Adapters) (workflows.Catalog, error) {
	c, err := load(path, adapters)
	if err != nil {
		return workflows.Catalog{}, err
	}
	return c.Catalog()
}

// LoadSnapshot loads and canonicalizes a manifest for publication.
func LoadSnapshot(path string, adapters Adapters) ([]byte, error) {
	c, err := load(path, adapters)
	if err != nil {
		return nil, err
	}
	return marshalCanonical(c)
}

func load(path string, adapters Adapters) (configDTO, error) {
	kind, err := formatOf(path)
	if err != nil {
		return configDTO{}, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return configDTO{}, newErrors(CodeIO, "", "resolve manifest path: %v", err)
	}
	f, err := os.Open(abs)
	if err != nil {
		return configDTO{}, newErrors(CodeIO, "", "%v", err)
	}
	defer f.Close()
	data, perr := readBounded(f, MaxManifestBytes, "")
	if perr != nil {
		return configDTO{}, Errors{perr}
	}

	c, err := decode(data, kind)
	if err != nil {
		return configDTO{}, err
	}
	c = c.normalized()
	// Validate before touching any instructions file, so that a path
	// escaping the manifest directory is never opened.
	var errs Errors
	c.validate(&errs, adapters, true)
	if len(errs) > 0 {
		return configDTO{}, errs
	}

	dir, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return configDTO{}, newErrors(CodeIO, "", "resolve manifest directory: %v", err)
	}
	if c, err = c.materialize(dir); err != nil {
		return configDTO{}, err
	}
	return c, nil
}

func formatOf(path string) (format, error) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".yaml", ".yml":
		return formatYAML, nil
	case ".json":
		return formatJSON, nil
	}
	return 0, newErrors(CodeInvalidPath, "", "manifest %q must have a .yaml, .yml or .json extension", path)
}

// materialize replaces every instructions_file by the content it names,
// read through an os.Root opened on dir so that the file cannot escape it.
func (c configDTO) materialize(dir string) (configDTO, error) {
	var pending []string
	for _, id := range sortedKeys(c.Profiles) {
		if c.Profiles[id].InstructionsFile != "" {
			pending = append(pending, id)
		}
	}
	if len(pending) == 0 && len(c.Skills) == 0 {
		return c, nil
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return configDTO{}, newErrors(CodeIO, "", "open manifest directory: %v", err)
	}
	defer func() { _ = root.Close() }()

	items := maps.Clone(c.Skills)
	for _, id := range sortedKeys(items) {
		item := items[id]
		if item.Path == "" {
			return configDTO{}, newErrors(CodeInvalidValue, joinPath("skills", id), "skill path is required in a manifest")
		}
		skill, err := readSkill(root, item.Path, id)
		if err != nil {
			return configDTO{}, newErrors(CodeInvalidValue, joinPath("skills", id), "%v", err)
		}
		item = Skill{Description: skill.Description}
		for _, file := range skill.Files {
			item.Files = append(item.Files, SkillFile{Path: file.Path, Data: base64.StdEncoding.EncodeToString(file.Data)})
		}
		items[id] = item
	}
	c.Skills = items
	profiles := maps.Clone(c.Profiles)
	var errs Errors
	for _, id := range pending {
		p := profiles[id]
		path := joinPath(joinPath("profiles", id), "instructions_file")
		text, perr := readInstructions(root, p.InstructionsFile, path)
		if perr != nil {
			errs = append(errs, perr)
			continue
		}
		p.Instructions, p.InstructionsFile = text, ""
		profiles[id] = p
	}
	if len(errs) > 0 {
		return configDTO{}, errs
	}
	c.Profiles = profiles
	return c, nil
}

func readInstructions(root *os.Root, name, path string) (string, *Error) {
	f, err := root.Open(filepath.FromSlash(name))
	if err != nil {
		return "", errorf(CodeIO, path, "open instructions file %q: %v", name, err)
	}
	defer f.Close()
	data, perr := readBounded(f, MaxInstructionsBytes, path)
	if perr != nil {
		return "", perr
	}
	if !utf8.Valid(data) {
		return "", errorf(CodeInvalidValue, path, "instructions file %q is not valid UTF-8", name)
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return "", errorf(CodeInvalidValue, path, "instructions file %q contains a NUL byte", name)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return "", errorf(CodeInvalidValue, path, "instructions file %q is empty", name)
	}
	return string(data), nil
}

// readBounded reads a regular file of at most limit bytes. The size is
// checked both before and while reading, since the file may grow.
func readBounded(f *os.File, limit int64, path string) ([]byte, *Error) {
	info, err := f.Stat()
	if err != nil {
		return nil, errorf(CodeIO, path, "%v", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errorf(CodeIO, path, "%s is not a regular file", f.Name())
	}
	if info.Size() > limit {
		return nil, errorf(CodeTooLarge, path, "%s exceeds %d bytes", f.Name(), limit)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, errorf(CodeIO, path, "read %s: %v", f.Name(), err)
	}
	if int64(len(data)) > limit {
		return nil, errorf(CodeTooLarge, path, "%s exceeds %d bytes", f.Name(), limit)
	}
	return data, nil
}

// Warnings reports direct servers granted to profiles, projects without the
// check that a workflow has, and dispatch limits that leave team members idle
// in a validated catalog.
func Warnings(c workflows.Catalog) []string {
	var warnings []string
	for _, id := range sortedKeys(c.Profiles) {
		for _, server := range c.Tools {
			if server.Kind == "mcp" && server.Mode == "direct" && workflows.GrantsServer(c.Profiles[id].Tools, server.Name, server.Expose) {
				warnings = append(warnings, fmt.Sprintf("direct MCP server %s bypasses the broker: calls are not checked or audited by GoWorkerAI", server.Name))
			}
		}
	}
	for _, name := range sortedKeys(c.Workflows) {
		flow := c.Workflows[name]
		if !slices.ContainsFunc(flow.Steps, func(step workflows.Step) bool { return len(step.Parallel) > 0 }) {
			continue
		}
		if c.MaxSlots == 1 {
			warnings = append(warnings, fmt.Sprintf("workflow %s runs parallel branches one at a time; raise max_slots to run them together", name))
		}
		for _, project := range flow.Projects {
			if c.Projects[project].MaxParallel == 1 {
				warnings = append(warnings, fmt.Sprintf("workflow %s runs parallel branches one at a time on project %s; raise the project's max_parallel", name, project))
			}
		}
	}
	return append(append(warnings, uncheckedWarnings(c)...), memberSizingWarnings(c)...)
}

// uncheckedWarnings names the projects whose tasks leave out the check step
// that a workflow has.
func uncheckedWarnings(c workflows.Catalog) []string {
	var warnings []string
	for _, name := range sortedKeys(c.Workflows) {
		for _, id := range sortedKeys(c.Projects) {
			w := c.Workflows[name]
			if len(c.Projects[id].Check.Argv) == 0 && w.AllowsProject(id) && slices.ContainsFunc(w.Steps, func(s workflows.Step) bool {
				return s.Kind == workflows.StepCheck || slices.ContainsFunc(s.Parallel, func(branch workflows.ParallelBranch) bool {
					return slices.ContainsFunc(branch.Steps, func(step workflows.Step) bool { return step.Kind == workflows.StepCheck })
				})
			}) {
				warnings = append(warnings, fmt.Sprintf("workflow %s checks nothing on project %s, which has no check command", name, id))
			}
		}
	}
	return warnings
}
