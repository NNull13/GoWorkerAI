package archtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const modulePrefix = "github.com/NNull13/GoWorkerAI/v2/"

type packageClass string

const (
	domain         packageClass = "domain"
	capability     packageClass = "capability"
	implementation packageClass = "implementation"
	testHelper     packageClass = "test helper"
	config         packageClass = "config"
	app            packageClass = "app"
	platform       packageClass = "platform"
	public         packageClass = "public"
	root           packageClass = "composition root"
)

type packageRole struct {
	class  packageClass
	parent string
}

func classify(path string) packageRole {
	relative, local := strings.CutPrefix(path, modulePrefix)
	if !local {
		return packageRole{}
	}
	prefixes := []struct {
		prefix string
		class  packageClass
	}{
		{"internal/tasks", domain},
		{"internal/workflows", domain},
		{"internal/triggers", domain},
		{"internal/rules", domain},
		{"internal/skills", domain},
		{"internal/functions", domain},
		{"internal/agents", capability},
		{"internal/tools", capability},
		{"internal/workspaces", capability},
		{"internal/storage", capability},
		{"internal/manifest", config},
		{"internal/api", app},
		{"internal/webhook", app},
		{"internal/hub/hubtest", root},
		{"internal/hub", app},
		{"internal/cli", app},
		{"internal/eval", app},
		{"internal/agentmcp", app},
		{"internal/platform", platform},
		{"internal/archtest", testHelper},
		{"internal/clitest", testHelper},
		{"examples", testHelper},
		{"evals/endurance", root},
		{"client", public},
		{"cmd/goworker", root},
	}
	for _, entry := range prefixes {
		if relative == entry.prefix {
			return packageRole{class: entry.class}
		}
		child, ok := strings.CutPrefix(relative, entry.prefix+"/")
		if !ok {
			continue
		}
		// The kinds of trigger are domain, except what reads their sources.
		if entry.class == capability || relative == "internal/triggers/github/gh" || below(path, "internal/triggers/mail/imap") {
			class := implementation
			if strings.Contains("/"+child+"/", "/internal/") {
				class = testHelper
			}
			return packageRole{class: class, parent: modulePrefix + entry.prefix}
		}
		if entry.class == app {
			return packageRole{class: app, parent: modulePrefix + entry.prefix}
		}
		return packageRole{class: entry.class}
	}
	return packageRole{}
}

// performsIO lists the standard packages that reach files, processes, databases
// or the network. The domain reaches them only through what it is given.
var performsIO = map[string]bool{
	"crypto/tls": true, "database/sql": true, "io/ioutil": true, "log": true, "log/slog": true, "net/http": true,
	"os": true, "os/exec": true, "os/signal": true, "syscall": true,
}

func permitsImport(from, to packageRole, source, target string, standard bool) bool {
	if source == modulePrefix+"internal/workflows" && (target == modulePrefix+"internal/skills" || target == modulePrefix+"internal/functions" || below(target, "internal/triggers")) {
		return true
	}
	// The parts of a domain package use it and each other.
	for _, parent := range []string{"internal/workflows", "internal/triggers"} {
		if source != modulePrefix+parent && below(source, parent) && below(target, parent) {
			return true
		}
	}
	if target == modulePrefix+"internal/rules" && (source == modulePrefix+"internal/workflows" || source == modulePrefix+"internal/triggers") {
		return true
	}
	if source == modulePrefix+"internal/skills" && target == "go.yaml.in/yaml/v3" {
		return true
	}
	switch from.class {
	case domain:
		return standard && !performsIO[target]
	case platform, public:
		return standard
	case root:
		return true
	}
	if !strings.HasPrefix(target, modulePrefix) {
		return true
	}
	switch from.class {
	case capability:
		return to.class == domain || to.class == platform
	case implementation:
		return target == from.parent || to.class == domain || to.class == platform || to.class == public
	case testHelper:
		return target == from.parent || to.class == domain || target == modulePrefix+"internal/clitest"
	case config:
		return to.class == domain || to.class == capability
	case app:
		if (source == modulePrefix+"internal/api" || source == modulePrefix+"internal/webhook") &&
			(target == modulePrefix+"internal/hub" || to.parent == modulePrefix+"internal/hub") {
			return true
		}
		// A package uses its own parts, and they may use each other but never it.
		if to.parent != "" && (to.parent == source || to.parent == from.parent) && to.class == app {
			return true
		}
		return to.class == domain || to.class == config || to.class == capability || to.class == platform || to.class == public
	default:
		return false
	}
}

// below reports whether path is the package at prefix or inside it.
func below(path, prefix string) bool {
	return path == modulePrefix+prefix || strings.HasPrefix(path, modulePrefix+prefix+"/")
}

type importEdge struct {
	from string
	to   string
}

type listedPackage struct {
	ImportPath string
	Imports    []string
}

func TestDependencyRules(t *testing.T) {
	if testing.Short() {
		t.Skip("dependency rules require go list")
	}
	gomod, err := runGo(t.Context(), "", "env", "GOMOD")
	if err != nil {
		t.Fatal(err)
	}
	moduleFile := strings.TrimSpace(string(gomod))
	if moduleFile == "" || moduleFile == os.DevNull {
		t.Fatal("go env GOMOD did not find the module root")
	}
	moduleDir := filepath.Dir(moduleFile)
	if err := recordPackageInputs(moduleDir); err != nil {
		t.Fatal(err)
	}

	t.Run("core", func(t *testing.T) {
		packages, err := listPackages(t.Context(), moduleDir)
		if err != nil {
			t.Fatal(err)
		}
		std, err := runGo(t.Context(), moduleDir, "list", "std")
		if err != nil {
			t.Fatal(err)
		}
		standard := make(map[string]bool)
		for _, path := range strings.Fields(string(std)) {
			standard[path] = true
		}

		// Keep one entry per existing violation, with a reason for retaining it.
		var allowed []struct{ from, to, reason string }
		unused := make(map[importEdge]bool)
		for _, entry := range allowed {
			unused[importEdge{entry.from, entry.to}] = true
		}
		for _, pkg := range packages {
			from := classify(pkg.ImportPath)
			if from.class == "" {
				t.Errorf("unclassified package %s", pkg.ImportPath)
				continue
			}
			for _, target := range pkg.Imports {
				to := classify(target)
				if strings.HasPrefix(target, modulePrefix) && to.class == "" {
					t.Errorf("%s imports unclassified package %s", pkg.ImportPath, target)
					continue
				}
				if permitsImport(from, to, pkg.ImportPath, target, standard[target]) {
					continue
				}
				edge := importEdge{pkg.ImportPath, target}
				if _, exists := unused[edge]; exists {
					unused[edge] = false
					continue
				}
				t.Errorf("forbidden import: %s (%s) -> %s", edge.from, from.class, edge.to)
			}
		}
		for _, entry := range allowed {
			if unused[importEdge{entry.from, entry.to}] {
				t.Errorf("remove the stale entry: %s -> %s (%s)", entry.from, entry.to, entry.reason)
			}
		}
	})

	t.Run("desktop", func(t *testing.T) {
		dir := filepath.Join(moduleDir, "desktop")
		info, err := os.Stat(dir)
		if errors.Is(err, os.ErrNotExist) {
			t.Skip("desktop module directory is absent")
		}
		if err != nil {
			t.Fatal(err)
		}
		if !info.IsDir() {
			t.Fatalf("desktop module path %s is not a directory", dir)
		}
		packages, err := listPackages(t.Context(), dir)
		if err != nil {
			var commandErr *exec.ExitError
			if errors.As(err, &commandErr) || errors.Is(err, exec.ErrNotFound) {
				t.Skipf("go list cannot run in the desktop module: %v", err)
			}
			t.Fatal(err)
		}
		for _, pkg := range packages {
			for _, target := range pkg.Imports {
				if strings.HasPrefix(target, modulePrefix+"internal/") {
					t.Errorf("forbidden desktop import: %s -> %s", pkg.ImportPath, target)
				}
			}
		}
	})
}

// Go's test cache tracks directories opened by this test process. The go list
// subprocess alone cannot invalidate a cached pass when package imports change.
func recordPackageInputs(moduleDir string) error {
	return filepath.WalkDir(moduleDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() || path == moduleDir {
			return nil
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata" || name == "vendor" {
			return filepath.SkipDir
		}
		return nil
	})
}

func listPackages(ctx context.Context, dir string) ([]listedPackage, error) {
	output, err := runGo(ctx, dir, "list", "-json", "./...")
	if err != nil {
		return nil, err
	}
	var packages []listedPackage
	decoder := json.NewDecoder(bytes.NewReader(output))
	for {
		var pkg listedPackage
		err := decoder.Decode(&pkg)
		if errors.Is(err, io.EOF) {
			return packages, nil
		}
		if err != nil {
			return nil, fmt.Errorf("decode go list output: %w", err)
		}
		packages = append(packages, pkg)
	}
}

func runGo(ctx context.Context, dir string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	output, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("go %s: %w", strings.Join(args, " "), ctx.Err())
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return nil, fmt.Errorf("go %s: %w\n%s", strings.Join(args, " "), err, exitErr.Stderr)
	}
	return output, err
}
