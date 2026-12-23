package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// CreateToken stores a scoped token with its audit event. A name is never
// used twice, so it returns storage.ErrConflict even for a revoked one.
func (s *Store) CreateToken(ctx context.Context, token storage.Token) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `INSERT INTO tokens (name, hash, scope, created_at, expires_at)
			VALUES (?, ?, ?, ?, ?) ON CONFLICT (name) DO NOTHING`,
			token.Name, token.Hash, token.Scope, token.CreatedAt.UnixMilli(), token.ExpiresAt.UnixMilli())
		if err != nil {
			return err
		}
		if requireChange(result) != nil {
			return fmt.Errorf("%w: token name %s was already used; choose another", storage.ErrConflict, token.Name)
		}
		return recordFields(ctx, tx, 0, 0, 0, tasks.TokenCreated, map[string]string{
			"name": token.Name, "scope": token.Scope, "expires_at": token.ExpiresAt.UTC().Format(time.RFC3339),
		}, s.nowMillis())
	})
}

// Tokens returns every scoped token, revoked and expired ones too, by name.
func (s *Store) Tokens(ctx context.Context) ([]storage.Token, error) {
	rows, err := s.readDB.QueryContext(ctx, "SELECT name, hash, scope, created_at, expires_at, revoked_at FROM tokens ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tokens := []storage.Token{}
	for rows.Next() {
		var token storage.Token
		var created, expires int64
		var revoked sql.NullInt64
		if err := rows.Scan(&token.Name, &token.Hash, &token.Scope, &created, &expires, &revoked); err != nil {
			return nil, err
		}
		token.CreatedAt, token.ExpiresAt = time.UnixMilli(created).UTC(), time.UnixMilli(expires).UTC()
		if revoked.Valid {
			token.RevokedAt = time.UnixMilli(revoked.Int64).UTC()
		}
		tokens = append(tokens, token)
	}
	return tokens, rows.Err()
}

// RevokeToken ends a scoped token for good. Revoking it again changes nothing.
func (s *Store) RevokeToken(ctx context.Context, name string) error {
	return s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		var revoked bool
		err := tx.QueryRowContext(ctx, "SELECT revoked_at IS NOT NULL FROM tokens WHERE name = ?", name).Scan(&revoked)
		if err != nil || revoked {
			return false, findError(err)
		}
		now := s.nowMillis()
		if _, err := tx.ExecContext(ctx, "UPDATE tokens SET revoked_at = ? WHERE name = ?", now, name); err != nil {
			return false, err
		}
		return true, recordFields(ctx, tx, 0, 0, 0, tasks.TokenRevoked, map[string]string{"name": name}, now)
	})
}
