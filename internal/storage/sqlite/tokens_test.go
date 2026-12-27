package sqlite

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestTokensAreStoredOncePerName(t *testing.T) {
	ctx := tasks.WithActor(t.Context(), tasks.Actor{Kind: tasks.ActorOperator})
	path := filepath.Join(t.TempDir(), "state.sqlite")
	s := openTestStore(t, path)
	created := time.UnixMilli(1_000).UTC()
	bot := storage.Token{Name: "bot", Hash: testHash("bot"), Scope: "operate", CreatedAt: created, ExpiresAt: created.Add(time.Hour)}
	if err := s.CreateToken(ctx, bot); err != nil {
		t.Fatal(err)
	}
	again := bot
	again.Hash = testHash("again")
	if err := s.CreateToken(ctx, again); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("second token of the same name = %v, want a conflict", err)
	}
	if got, err := s.Tokens(ctx); err != nil || len(got) != 1 || got[0] != bot {
		t.Fatalf("tokens = %+v, %v", got, err)
	}

	if err := s.RevokeToken(ctx, "nobody"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("revoke an unknown token = %v", err)
	}
	for range 2 {
		if err := s.RevokeToken(ctx, "bot"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateToken(ctx, again); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("reuse of a revoked name = %v, want a conflict", err)
	}
	if got, err := s.Tokens(ctx); err != nil || len(got) != 1 || got[0].RevokedAt.IsZero() || got[0].Hash != bot.Hash {
		t.Fatalf("tokens after the revocation = %+v, %v", got, err)
	}

	events, err := s.EventsAfter(ctx, 0, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, event := range events {
		got = append(got, string(event.Kind)+" "+string(event.Data))
	}
	want := []string{
		`token_created {"actor":{"kind":"operator"},"expires_at":"1970-01-01T01:00:01Z","name":"bot","scope":"operate"}`,
		`token_revoked {"actor":{"kind":"operator"},"name":"bot"}`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("events:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
