// Package access keeps who may enter and what the tools may read: the API tokens
// of other programs and the secrets of the tools.
package access

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
)

// Access creates and checks tokens, and keeps the secrets of tools.
type Access struct {
	Store storage.Store
	Files statedir.Dir
	Now   func() time.Time
	// PolicyLock keeps a published configuration still while it is read.
	PolicyLock *sync.Mutex
	// ProbeTool connects a tool that need not be published.
	ProbeTool ToolProbe
}

// ErrTokenInvalid reports a scoped token that is unknown, expired or revoked.
var ErrTokenInvalid = errors.New("invalid operator token")

// tokenName is what a scoped token may be called. The name becomes a file
// name, so it has no separators or dots, and no upper case because some file
// systems ignore it.
var tokenName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// CreateToken stores a scoped token that lives for lifetime and writes its
// secret to a new private file, whose path it returns. Nothing else ever holds
// the secret. The token is stored before the file is written, so a file always
// belongs to a stored token, and a token whose file could not be written is
// one that nobody can use; it is revoked.
func (h *Access) CreateToken(ctx context.Context, name string, lifetime time.Duration) (token storage.Token, path string, err error) {
	if !tokenName.MatchString(name) {
		return storage.Token{}, "", &fault.Error{Kind: fault.InputInvalid, Err: errors.New("a token name has 1 to 32 lowercase letters, digits, hyphens or underscores and starts with a letter or digit")}
	}
	if lifetime <= 0 {
		return storage.Token{}, "", &fault.Error{Kind: fault.InputInvalid, Err: errors.New("a token must expire in the future")}
	}
	dir, err := h.tokenDir()
	if err != nil {
		return storage.Token{}, "", err
	}
	path = filepath.Join(dir, name+".token")
	// Checked here only so a leftover file does not use up the name; writing
	// the file refuses an existing one by itself.
	switch _, err = os.Lstat(path); {
	case err == nil:
		return storage.Token{}, "", storage.Describe(storage.ErrConflict, "%s already exists", path)
	case !errors.Is(err, fs.ErrNotExist):
		return storage.Token{}, "", err
	}
	raw := make([]byte, 32)
	if _, err = rand.Read(raw); err != nil {
		return storage.Token{}, "", fmt.Errorf("generate token: %w", err)
	}
	secret := hex.EncodeToString(raw)
	now := h.Now()
	token = storage.Token{Name: name, Hash: tokenHash(secret), Scope: client.ScopeOperate, CreatedAt: now, ExpiresAt: now.Add(lifetime)}
	if err := h.Store.CreateToken(ctx, token); err != nil {
		return storage.Token{}, "", err
	}
	if err := writeNewFile(path, secret+"\n"); err != nil {
		return storage.Token{}, "", errors.Join(fmt.Errorf("write token file: %w", err), h.Store.RevokeToken(context.WithoutCancel(ctx), name))
	}
	return token, path, nil
}

// tokenDir returns the private directory of the token files, creating it if
// needed. A symbolic link in its place is refused.
func (h *Access) tokenDir() (string, error) {
	dir := h.Files.Tokens()
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("token directory must be private: %s", dir)
	}
	return dir, nil
}

// writeNewFile writes a file only its owner can read. It never follows a link
// or replaces a file at path, and leaves nothing behind when it fails.
func writeNewFile(path, content string) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.WriteString(content)
	if err = errors.Join(err, file.Close()); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}

// Tokens lists the scoped tokens, revoked and expired ones too.
func (h *Access) Tokens(ctx context.Context) ([]storage.Token, error) {
	return h.Store.Tokens(ctx)
}

// RevokeToken ends a scoped token at once and deletes its file.
func (h *Access) RevokeToken(ctx context.Context, name string) error {
	if err := h.Store.RevokeToken(ctx, name); err != nil {
		return err
	}
	// The store knows the name, so it is a valid file name.
	dir, err := h.tokenDir()
	if err == nil {
		err = os.Remove(filepath.Join(dir, name+".token"))
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("token %s is revoked but its file stays: %w", name, err)
	}
	return nil
}

// AuthenticateToken returns the live scoped token with this secret. It reads
// the store on every call, so a revocation applies to the next request, and
// fails with ErrTokenInvalid for a token that is unknown, revoked or expired.
func (h *Access) AuthenticateToken(ctx context.Context, secret string) (storage.Token, error) {
	if h == nil || h.Store == nil {
		return storage.Token{}, ErrTokenInvalid
	}
	tokens, err := h.Store.Tokens(ctx)
	if err != nil {
		return storage.Token{}, err
	}
	hash := []byte(tokenHash(secret))
	var found *storage.Token
	for i := range tokens {
		if subtle.ConstantTimeCompare(hash, []byte(tokens[i].Hash)) == 1 {
			found = &tokens[i]
		}
	}
	if found == nil {
		return storage.Token{}, ErrTokenInvalid
	}
	if state := h.TokenState(*found); state != TokenActive {
		return storage.Token{}, fmt.Errorf("%w: token %s is %s; a person can create another", ErrTokenInvalid, found.Name, state)
	}
	return *found, nil
}

// TokenActive is the state of a token that authenticates.
const TokenActive = "active"

// TokenState says whether a scoped token is active, expired or revoked.
func (h *Access) TokenState(token storage.Token) string {
	switch {
	case !token.RevokedAt.IsZero():
		return "revoked"
	case !h.Now().Before(token.ExpiresAt):
		return "expired"
	default:
		return TokenActive
	}
}

func tokenHash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}
