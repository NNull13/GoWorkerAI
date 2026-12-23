package archtest

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var updateNotices = flag.Bool("update-notices", false, "rewrite THIRD_PARTY_NOTICES.md from the module cache")

const noticesFile = "../../THIRD_PARTY_NOTICES.md"

// releaseTargets are the platforms .goreleaser.yaml builds.
var releaseTargets = [][2]string{{"darwin", "amd64"}, {"darwin", "arm64"}, {"linux", "amd64"}, {"linux", "arm64"}}

// linkedModule is a module whose code is linked into the goworker binary.
type linkedModule struct{ path, version, dir string }

// Every module linked into the released binary must carry its license and
// notice files in THIRD_PARTY_NOTICES.md, which the release archives ship.
// After a dependency change, run:
//
//	go test ./internal/archtest -run ThirdPartyNotices -update-notices
func TestThirdPartyNoticesCoverEveryLinkedModule(t *testing.T) {
	if testing.Short() {
		t.Skip("the linked modules come from go list")
	}
	modules := linkedModules(t)
	if *updateNotices {
		if err := os.WriteFile(noticesFile, renderNotices(t, modules), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	notices, err := os.ReadFile(noticesFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range modules {
		if !bytes.Contains(notices, []byte("\n## "+m.path+" "+m.version+"\n")) {
			t.Errorf("the binary links %s %s, which THIRD_PARTY_NOTICES.md does not list; rerun with -update-notices", m.path, m.version)
		}
	}
}

// linkedModules returns the modules that any release target links, sorted by path.
func linkedModules(t *testing.T) []linkedModule {
	t.Helper()
	seen := make(map[string]linkedModule)
	for _, target := range releaseTargets {
		cmd := exec.CommandContext(t.Context(), "go", "list", "-deps",
			"-f", "{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}", "../../cmd/goworker")
		cmd.Env = append(os.Environ(), "GOOS="+target[0], "GOARCH="+target[1], "CGO_ENABLED=0")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("go list for %s/%s: %v", target[0], target[1], err)
		}
		for line := range strings.Lines(string(out)) {
			fields := strings.SplitN(strings.TrimSpace(line), " ", 3)
			if len(fields) == 3 {
				seen[fields[0]] = linkedModule{path: fields[0], version: fields[1], dir: fields[2]}
			}
		}
	}
	modules := make([]linkedModule, 0, len(seen))
	for _, m := range seen {
		modules = append(modules, m)
	}
	slices.SortFunc(modules, func(a, b linkedModule) int { return strings.Compare(a.path, b.path) })
	return modules
}

// renderNotices copies the license, notice, patents and authors files of the
// Go standard library and of each module.
func renderNotices(t *testing.T, modules []linkedModule) []byte {
	t.Helper()
	var b bytes.Buffer
	b.WriteString("# Third-party notices\n\nThe `goworker` binary links the Go standard library and the modules below. Each section reproduces the license and notice files that it ships. The project's own license is in [LICENCE](LICENCE). This file is generated: see `internal/archtest/notices_test.go`.\n")
	goroot, err := exec.CommandContext(t.Context(), "go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	section(t, &b, "Go standard library", strings.TrimSpace(string(goroot)), []string{"LICENSE", "PATENTS"})
	for _, m := range modules {
		entries, err := os.ReadDir(m.dir)
		if err != nil {
			t.Fatal(err)
		}
		var files []string
		for _, e := range entries {
			name := strings.ToLower(e.Name())
			if e.Type().IsRegular() && slices.ContainsFunc([]string{"licen", "copying", "notice", "patents", "authors"}, func(p string) bool { return strings.HasPrefix(name, p) }) {
				files = append(files, e.Name())
			}
		}
		if len(files) == 0 {
			t.Fatalf("%s %s ships no license file", m.path, m.version)
		}
		section(t, &b, m.path+" "+m.version, m.dir, files)
	}
	return b.Bytes()
}

func section(t *testing.T, b *bytes.Buffer, title, dir string, files []string) {
	t.Helper()
	fmt.Fprintf(b, "\n## %s\n", title)
	for _, name := range files {
		text, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(b, "\n### %s\n\n~~~~text\n%s\n~~~~\n", name, bytes.TrimRight(text, "\n\r\t "))
	}
}
