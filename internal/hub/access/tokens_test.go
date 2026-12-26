package access_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/access"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
)

// tokenHub returns a hub whose clock reads *now, with its state directory.
func tokenHub(t *testing.T, now *time.Time) (h *hub.Hub, stateDir string) {
	t.Helper()
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	stateDir = t.TempDir()
	return hub.New(hub.Deps{Store: db, StateDir: stateDir, Now: func() time.Time { return *now }}), stateDir
}

func readSecret(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

func TestScopedTokenLifecycle(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	h, dir := tokenHub(t, &now)
	token, path, err := h.CreateToken(t.Context(), "bot", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "tokens", "bot.token"); path != want {
		t.Fatalf("path = %q, want %q", path, want)
	}
	for file, mode := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700} {
		if info, err := os.Lstat(file); err != nil || info.Mode().Perm() != mode {
			t.Fatalf("%s: %v, %v, want mode %o", file, info, err, mode)
		}
	}
	secret := readSecret(t, path)
	if len(secret) != 64 || secret == token.Hash {
		t.Fatalf("secret has %d characters", len(secret))
	}
	if got, err := h.AuthenticateToken(t.Context(), secret); err != nil || got.Name != "bot" {
		t.Fatalf("authenticate = %+v, %v", got, err)
	}
	for _, other := range []string{"", secret[1:], token.Hash} {
		if _, err := h.AuthenticateToken(t.Context(), other); !errors.Is(err, access.ErrTokenInvalid) {
			t.Fatalf("authenticate with another secret = %v", err)
		}
	}

	now = now.Add(time.Hour - time.Millisecond)
	if _, err := h.AuthenticateToken(t.Context(), secret); err != nil {
		t.Fatalf("just before it expires = %v", err)
	}
	now = now.Add(time.Millisecond)
	if _, err := h.AuthenticateToken(t.Context(), secret); !errors.Is(err, access.ErrTokenInvalid) || !strings.Contains(err.Error(), "bot is expired") {
		t.Fatalf("expired token = %v", err)
	}
	now = now.Add(-time.Hour)

	if err := h.RevokeToken(t.Context(), "bot"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.AuthenticateToken(t.Context(), secret); !errors.Is(err, access.ErrTokenInvalid) || !strings.Contains(err.Error(), "bot is revoked") {
		t.Fatalf("revoked token = %v", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("token file after the revocation: %v", err)
	}
	if err := h.RevokeToken(t.Context(), "bot"); err != nil {
		t.Fatalf("second revocation = %v", err)
	}
	if err := h.RevokeToken(t.Context(), "../bot"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("revoke an unknown name = %v", err)
	}
}

func TestCreateTokenRefusesBadRequests(t *testing.T) {
	now := time.Now()
	h, dir := tokenHub(t, &now)
	for _, name := range []string{"", ".", "..", "../bot", "a/b", `a\b`, "a.b", "-bot", "_bot", "Bot", "a b", "bot\n", "bót", "a\x00", strings.Repeat("a", 33)} {
		var hubErr *fault.Error
		if _, _, err := h.CreateToken(t.Context(), name, time.Hour); !errors.As(err, &hubErr) || hubErr.Kind != fault.InputInvalid {
			t.Errorf("name %q = %v, want an input error", name, err)
		}
	}
	for _, lifetime := range []time.Duration{0, -time.Hour} {
		if _, _, err := h.CreateToken(t.Context(), "bot", lifetime); err == nil {
			t.Errorf("lifetime %s was accepted", lifetime)
		}
	}
	if tokens, err := h.Tokens(t.Context()); err != nil || len(tokens) != 0 {
		t.Fatalf("tokens = %+v, %v", tokens, err)
	}
	if entries, err := os.ReadDir(filepath.Join(dir, "tokens")); err == nil && len(entries) > 0 {
		t.Fatalf("files = %v", entries)
	}
}

// Whatever is in the way of the token file is left alone, and no usable token
// remains.
func TestCreateTokenNeverWritesOverOrThroughAnotherFile(t *testing.T) {
	for _, tt := range []struct {
		name  string
		setup func(t *testing.T, dir, outside string) error
	}{
		{"existing file", func(t *testing.T, dir, _ string) error {
			t.Helper()
			return errors.Join(os.Mkdir(dir, 0o700), os.WriteFile(filepath.Join(dir, "bot.token"), []byte("kept"), 0o600))
		}},
		{"dangling link", func(t *testing.T, dir, outside string) error {
			t.Helper()
			return errors.Join(os.Mkdir(dir, 0o700), os.Symlink(filepath.Join(outside, "target"), filepath.Join(dir, "bot.token")))
		}},
		{"linked directory", func(t *testing.T, dir, outside string) error {
			t.Helper()
			return os.Symlink(outside, dir)
		}},
		{"shared directory", func(t *testing.T, dir, _ string) error {
			t.Helper()
			return errors.Join(os.Mkdir(dir, 0o700), os.Chmod(dir, 0o755))
		}},
		{"directory without write permission", func(t *testing.T, dir, _ string) error {
			t.Helper()
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			return os.Mkdir(dir, 0o500)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if os.Geteuid() == 0 {
				t.Skip("root ignores file permissions")
			}
			now := time.Now()
			h, state := tokenHub(t, &now)
			outside := t.TempDir()
			dir := filepath.Join(state, "tokens")
			if err := tt.setup(t, dir, outside); err != nil {
				t.Fatal(err)
			}
			if _, _, err := h.CreateToken(t.Context(), "bot", time.Hour); err == nil {
				t.Fatal("the token was created")
			}
			tokens, err := h.Tokens(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for _, token := range tokens {
				if h.TokenState(token) == access.TokenActive {
					t.Fatalf("a token without a file stays active: %+v", token)
				}
			}
			if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
				t.Fatalf("wrote outside the token directory: %v, %v", entries, err)
			}
			if data, err := os.ReadFile(filepath.Join(dir, "bot.token")); err == nil && string(data) != "kept" {
				t.Fatalf("file replaced with %q", data)
			}
		})
	}
}
