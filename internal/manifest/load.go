package manifest

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/internal/skills"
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

// LoadWarnings reports direct servers granted to profiles in a valid manifest.
func LoadWarnings(path string, adapters Adapters) ([]string, error) {
	c, err := Load(path, adapters)
	if err != nil {
		return nil, err
	}
	return Warnings(c), nil
}

// Warnings reports direct servers granted to profiles and dispatch limits
// that leave team members idle in a validated catalog.
func Warnings(c workflows.Catalog) []string {
	var warnings []string
	for _, id := range sortedKeys(c.Profiles) {
		for _, server := range c.Tools {
			if server.Kind != "mcp" || server.Mode != "direct" {
				continue
			}
			for _, grant := range c.Profiles[id].Tools {
				if grant == server.Name || grant == server.Name+".*" || (strings.HasPrefix(grant, server.Name+".") && slices.Contains(server.Expose, strings.TrimPrefix(grant, server.Name+"."))) {
					warnings = append(warnings, fmt.Sprintf("direct MCP server %s bypasses the broker: calls are not checked or audited by GoWorkerAI", server.Name))
					break
				}
			}
		}
	}
	return append(warnings, memberSizingWarnings(c)...)
}

// readSkill rejects symlinks in every component and bounds files as they are read.
func readSkill(root *os.Root, dir, name string) (skills.Skill, error) {
	value := skills.Skill{Name: name}
	current := "."
	for _, part := range strings.Split(filepath.ToSlash(dir), "/") {
		if part == "." {
			continue
		}
		if part == ".." || part == "" {
			return value, errors.New("invalid skill path")
		}
		current = filepath.Join(current, part)
		info, err := root.Lstat(current)
		if err != nil {
			return value, err
		}
		if !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
			return value, errors.New("skill path contains a non-directory or symlink")
		}
	}
	total := 0
	var walk func(string, string) error
	walk = func(path, rel string) error {
		f, err := root.Open(path)
		if err != nil {
			return err
		}
		entries, err := f.ReadDir(-1)
		f.Close()
		if err != nil {
			return err
		}
		slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
		for _, entry := range entries {
			full, child := filepath.Join(path, entry.Name()), filepath.Join(rel, entry.Name())
			info, err := root.Lstat(full)
			if err != nil {
				return err
			}
			if info.Mode()&fs.ModeSymlink != 0 {
				return fmt.Errorf("symlink %q is not allowed", child)
			}
			if info.IsDir() {
				if err := walk(full, child); err != nil {
					return err
				}
				continue
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("%q is not a regular file", child)
			}
			if len(value.Files) >= skills.MaxFiles {
				return errors.New("skill exceeds file limit")
			}
			file, err := root.Open(full)
			if err != nil {
				return err
			}
			data, perr := readBounded(file, int64(skills.MaxBytes-total), child)
			file.Close()
			if perr != nil {
				return perr
			}
			total += len(data)
			value.Files = append(value.Files, skills.File{Path: filepath.ToSlash(child), Data: data})
		}
		return nil
	}
	if err := walk(current, ""); err != nil {
		return value, err
	}
	for _, f := range value.Files {
		if f.Path == "SKILL.md" {
			n, description, err := skills.Parse(f.Data)
			if err != nil {
				return value, err
			}
			if n != name {
				return value, fmt.Errorf("skill name %q does not match %q", n, name)
			}
			value.Description = description
		}
	}
	if err := skills.Validate(value); err != nil {
		return value, err
	}
	return value, nil
}
