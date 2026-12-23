package api

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// defaultTokenLifetime is how long a scoped token lives unless asked otherwise.
const defaultTokenLifetime = 30 * 24 * time.Hour

// caller is who sent an authenticated operator request.
type caller struct {
	tasks.Actor
	scope   string
	expires *time.Time
}

// source is the Source of the tasks the caller submits; empty is the operator.
func (c caller) source() string {
	if c.Kind == tasks.ActorToken {
		return "token/" + c.Name
	}
	return ""
}

type callerKey struct{}

func callerOf(r *http.Request) caller {
	c, _ := r.Context().Value(callerKey{}).(caller)
	return c
}

// requireOperator wraps an operator handler. Reads pass without credentials.
// Every other method needs a credential that has scope; a route registered
// without one needs client.ScopeAll. Credentials that are not a live operator
// or scoped token are refused on every route, so an agent token never reaches
// an operator handler, not even a read. The handler's context names the actor
// for the audit events it causes.
func (s *server) requireOperator(scope string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		read := r.Method == http.MethodGet || r.Method == http.MethodHead
		headers := r.Header.Values("Authorization")
		if len(headers) == 0 {
			if read {
				next(w, r)
				return
			}
			tokenRequired(w)
			return
		}
		who, ok := s.authenticate(w, r, headers)
		if !ok {
			return
		}
		ctx := context.WithValue(tasks.WithActor(r.Context(), who.Actor), callerKey{}, who)
		r = r.WithContext(ctx)
		if read || allow(w, r, scope) {
			next(w, r)
		}
	}
}

func tokenRequired(w http.ResponseWriter) {
	problem(w, http.StatusUnauthorized, "OPERATOR_TOKEN_REQUIRED", errors.New("this action needs an operator token and the request has none"))
}

// authenticate resolves the credentials of an operator request, or answers it
// with the refusal.
func (s *server) authenticate(w http.ResponseWriter, r *http.Request, headers []string) (caller, bool) {
	secret, ok := bearerToken(headers)
	if !ok {
		problem(w, http.StatusUnauthorized, "OPERATOR_TOKEN_INVALID", hub.ErrTokenInvalid)
		return caller{}, false
	}
	if len(s.operatorToken) > 0 && subtle.ConstantTimeCompare([]byte(secret), s.operatorToken) == 1 {
		return caller{Actor: tasks.Actor{Kind: tasks.ActorOperator}, scope: client.ScopeAll}, true
	}
	if _, agent := s.hub.AgentSession(secret); agent {
		problem(w, http.StatusForbidden, "FORBIDDEN_AGENT", errors.New("agent credentials cannot access operator routes"))
		return caller{}, false
	}
	token, err := s.hub.AuthenticateToken(r.Context(), secret)
	switch {
	case errors.Is(err, hub.ErrTokenInvalid):
		problem(w, http.StatusUnauthorized, "OPERATOR_TOKEN_INVALID", err)
		return caller{}, false
	case err != nil:
		respond(w, nil, err)
		return caller{}, false
	}
	return caller{Actor: tasks.Actor{Kind: tasks.ActorToken, Name: token.Name}, scope: token.Scope, expires: &token.ExpiresAt}, true
}

// allow reports whether the caller has scope, and answers the request with the
// refusal when it does not. Only client.ScopeOperate can be had without
// client.ScopeAll.
func allow(w http.ResponseWriter, r *http.Request, scope string) bool {
	who := callerOf(r)
	if who.scope == client.ScopeAll || scope == client.ScopeOperate && who.scope == client.ScopeOperate {
		return true
	}
	personRequired(w, fmt.Errorf("a person must do this: token %s has scope %s", who.Name, who.scope))
	return false
}

func personRequired(w http.ResponseWriter, err error) {
	problem(w, http.StatusForbidden, "PERSON_REQUIRED", err)
}

func (s *server) handleWhoAmI(w http.ResponseWriter, r *http.Request) {
	who := callerOf(r)
	if who.Kind == "" {
		tokenRequired(w)
		return
	}
	respond(w, client.Identity{Actor: client.Actor(who.Actor), Scope: who.scope, ExpiresAt: who.expires}, nil)
}

func (s *server) handleTokens(w http.ResponseWriter, r *http.Request) {
	tokens, err := s.hub.Tokens(r.Context())
	respond(w, wireList(tokens, s.wireToken), err)
}

func (s *server) handleCreateToken(w http.ResponseWriter, r *http.Request) {
	var req client.CreateTokenRequest
	if !decode(w, r, &req, client.MaxCreateTokenBytes) {
		return
	}
	lifetime := defaultTokenLifetime
	if req.ExpiresIn != "" {
		var err error
		if lifetime, err = time.ParseDuration(req.ExpiresIn); err != nil {
			problem(w, http.StatusBadRequest, "INVALID_REQUEST", fmt.Errorf("invalid expires_in duration: %w", err))
			return
		}
	}
	token, path, err := s.hub.CreateToken(r.Context(), req.Name, lifetime)
	result := s.wireToken(token)
	result.Path = path
	respond(w, result, err)
}

func (s *server) handleRevokeToken(w http.ResponseWriter, r *http.Request) {
	err := s.hub.RevokeToken(r.Context(), r.PathValue("name"))
	respond(w, client.Acceptance{Accepted: err == nil}, err)
}

func (s *server) wireToken(token storage.Token) client.Token {
	out := client.Token{Name: token.Name, Scope: token.Scope, State: s.hub.TokenState(token), CreatedAt: token.CreatedAt, ExpiresAt: token.ExpiresAt}
	if !token.RevokedAt.IsZero() {
		out.RevokedAt = &token.RevokedAt
	}
	return out
}
