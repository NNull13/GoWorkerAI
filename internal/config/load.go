package config

import (
	"bytes"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// Load reads the trusted operator manifest at path and returns its
// normalized, validated and self-contained form.
//
// The format follows the file extension: .yaml and .yml are YAML, .json is
// JSON. Decoding is strict as described in the package documentation, and
// the read is bounded by MaxManifestBytes.
//
// A profile's instructions_file is resolved relative to the manifest
// directory, after resolving symbolic links in that directory's path, and
// every symbolic link it traverses must stay inside that directory. Its
// content, bounded by MaxInstructionsBytes, replaces InstructionsFile in
// Profile.Instructions, so later edits to the file need another Load.
func Load(path string, adapters Adapters) (Config, error) {
	kind, err := formatOf(path)
	if err != nil {
		return Config{}, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return Config{}, newErrors(CodeIO, "", "resolve manifest path: %v", err)
	}
	f, err := os.Open(abs)
	if err != nil {
		return Config{}, newErrors(CodeIO, "", "%v", err)
	}
	defer f.Close()
	data, perr := readBounded(f, MaxManifestBytes, "")
	if perr != nil {
		return Config{}, Errors{perr}
	}

	c, err := decode(data, kind)
	if err != nil {
		return Config{}, err
	}
	c = c.normalized(adapters)
	// Validate before touching any instructions file, so that a path
	// escaping the manifest directory is never opened.
	var errs Errors
	c.validate(&errs, adapters)
	if len(errs) > 0 {
		return Config{}, errs
	}

	dir, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return Config{}, newErrors(CodeIO, "", "resolve manifest directory: %v", err)
	}
	if c, err = c.materialize(dir); err != nil {
		return Config{}, err
	}
	if err := c.validateSnapshot(adapters); err != nil {
		return Config{}, err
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
func (c Config) materialize(dir string) (Config, error) {
	var pending []string
	for _, id := range sortedKeys(c.Profiles) {
		if c.Profiles[id].InstructionsFile != "" {
			pending = append(pending, id)
		}
	}
	if len(pending) == 0 {
		return c, nil
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return Config{}, newErrors(CodeIO, "", "open manifest directory: %v", err)
	}
	defer root.Close()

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
		return Config{}, errs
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
