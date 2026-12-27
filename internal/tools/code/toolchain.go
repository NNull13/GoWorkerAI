package code

import (
	"archive/tar"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/functions"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
)

// goRelease is the version of Go that the daemon downloads when the computer has
// none, with the sum of its archive for each system.
const goRelease = "go1.27.5"

type archive struct {
	sum  string
	size int64
}

var goArchives = map[string]archive{
	"darwin-amd64": {"830cfc7aa9cac957f03908131bee2a0e0e5d5b22f1596e2b5dcdd8740e1ee597", 71849432},
	"darwin-arm64": {"fc3e42ad253316ca380b8c79650e5949a2070035240bcba14020400eef19d2b0", 68324942},
	"linux-amd64":  {"174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91", 70771336},
	"linux-arm64":  {"6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb", 67208130},
}

// oldestGo and oldestPython are the versions that the harness needs.
var (
	oldestGo     = [2]int{1, 22}
	oldestPython = [2]int{3, 8}
	versionText  = regexp.MustCompile(`(\d+)\.(\d+)(?:\.\d+)?`)
)

// maxUnpacked bounds what an archive may write.
const maxUnpacked = 1 << 30

// Languages says which languages this computer can run.
func (w *Workshop) Languages(ctx context.Context) []tools.Language {
	list := []tools.Language{{Name: functions.Go}, {Name: functions.Python}}
	for i := range list {
		if path, version, err := w.find(ctx, list[i].Name); err == nil {
			list[i].Path, list[i].Version = path, version
		}
	}
	if a, ok := goArchives[runtime.GOOS+"-"+runtime.GOARCH]; ok && list[0].Path == "" {
		list[0].Download = a.size
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	list[0].Installing = w.installing
	return list
}

// find returns the program of a language. The PATH of a daemon that the system
// started can lack the usual places, so it looks there too.
func (w *Workshop) find(ctx context.Context, language string) (path, version string, err error) {
	w.mu.Lock()
	known, ok := w.found[language]
	w.mu.Unlock()
	if ok {
		if _, err := os.Stat(known.path); err == nil {
			return known.path, known.version, nil
		}
	}
	names, args, oldest := []string{"go"}, "version", oldestGo
	places := []string{filepath.Join(w.Dir, "go", "bin"), "/usr/local/go/bin", "/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/snap/bin"}
	if language == functions.Python {
		names, args, oldest = []string{"python3", "python"}, "--version", oldestPython
		places = places[2:5]
	}
	for _, name := range names {
		var candidates []string
		if path, err := exec.LookPath(name); err == nil {
			candidates = append(candidates, path)
		}
		for _, place := range places {
			candidates = append(candidates, filepath.Join(place, name))
		}
		for _, candidate := range candidates {
			if version, ok := versionOf(ctx, candidate, args, oldest); ok {
				w.mu.Lock()
				w.found[language] = program{candidate, version}
				w.mu.Unlock()
				return candidate, version, nil
			}
		}
	}
	return "", "", fmt.Errorf("%w: %s", tools.ErrNoLanguage, language)
}

func versionOf(ctx context.Context, path, arg string, oldest [2]int) (string, bool) {
	if info, err := os.Stat(path); err != nil || info.IsDir() {
		return "", false
	}
	var out process.Bounded
	outcome, err := process.Run(ctx, process.Spec{Argv: []string{path, arg}, Env: []string{"GOTOOLCHAIN=local"}, Stdout: &out, Timeout: 10 * time.Second})
	if err != nil || outcome.Err() != nil || outcome.ExitCode() != 0 {
		return "", false
	}
	m := versionText.FindStringSubmatch(out.String())
	if m == nil {
		return "", false
	}
	var major, minor int
	if _, err := fmt.Sscan(m[1], &major); err != nil {
		return "", false
	}
	if _, err := fmt.Sscan(m[2], &minor); err != nil {
		return "", false
	}
	return m[0], major > oldest[0] || major == oldest[0] && minor >= oldest[1]
}

// InstallGo downloads Go for the daemon alone. It checks the sum before it
// unpacks, and nothing takes its place until all of it is there.
func (w *Workshop) InstallGo(ctx context.Context) error {
	system := runtime.GOOS + "-" + runtime.GOARCH
	wanted, ok := goArchives[system]
	if w.archive != nil {
		wanted, ok = *w.archive, true
	}
	if !ok {
		return fmt.Errorf("go cannot be downloaded for %s: install it from go.dev", system)
	}
	w.mu.Lock()
	if w.installing {
		w.mu.Unlock()
		return errors.New("go is already being downloaded")
	}
	w.installing = true
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		w.installing = false
		delete(w.found, functions.Go)
		w.mu.Unlock()
	}()
	if err := os.MkdirAll(w.Dir, 0o700); err != nil {
		return err
	}
	temp, err := os.MkdirTemp(w.Dir, "download-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(temp) }()
	file := filepath.Join(temp, "go.tar.gz")
	if err := download(ctx, cmp.Or(w.downloads, "https://go.dev/dl/")+goRelease+"."+system+".tar.gz", file, wanted); err != nil {
		return err
	}
	if err := unpack(file, temp); err != nil {
		return err
	}
	place := filepath.Join(w.Dir, "go")
	if err := os.RemoveAll(place); err != nil {
		return err
	}
	return os.Rename(filepath.Join(temp, "go"), place)
}

func download(ctx context.Context, url, path string, wanted archive) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("download Go: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("download Go: the server answered %s", res.Status)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	sum := sha256.New()
	_, err = io.Copy(io.MultiWriter(file, sum), io.LimitReader(res.Body, wanted.size+1))
	if err = errors.Join(err, file.Close()); err != nil {
		return fmt.Errorf("download Go: %w", err)
	}
	if hex.EncodeToString(sum.Sum(nil)) != wanted.sum {
		return errors.New("download Go: what came is not the version that this program expects")
	}
	return nil
}

// unpack writes an archive below dir, and refuses what would land elsewhere.
func unpack(path, dir string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	compressed, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	left := int64(maxUnpacked)
	for reader := tar.NewReader(compressed); ; {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := filepath.Clean(filepath.FromSlash(header.Name))
		if !filepath.IsLocal(name) || name != "go" && !strings.HasPrefix(name, "go"+string(filepath.Separator)) {
			return fmt.Errorf("the archive has an unexpected path %q", header.Name)
		}
		switch header.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(name, 0o700)
		case tar.TypeReg:
			if left -= header.Size; left < 0 {
				return errors.New("the archive is too large")
			}
			err = writeEntry(root, name, header, reader)
		default:
			err = fmt.Errorf("the archive has an unexpected entry %q", header.Name)
		}
		if err != nil {
			return err
		}
	}
}

func writeEntry(root *os.Root, name string, header *tar.Header, from io.Reader) error {
	if err := root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return err
	}
	mode := os.FileMode(0o600)
	if header.Mode&0o100 != 0 {
		mode = 0o700
	}
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.CopyN(file, from, header.Size)
	return errors.Join(err, file.Close())
}
