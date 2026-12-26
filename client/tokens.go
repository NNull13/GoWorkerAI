package client

import (
	"context"
	"net/http"
	"time"
)

// Scopes of an operator credential.
const (
	// ScopeAll is what the daemon's own operator token allows: everything.
	ScopeAll = "all"
	// ScopeOperate is what a scoped token allows: submit, resubmit, repin and
	// handle tasks, fire triggers, request changes at an approval, and cancel
	// the tasks it submitted. It never decides for a person.
	ScopeOperate = "operate"
)

// MaxCreateTokenBytes limits a token creation request body.
const MaxCreateTokenBytes = 4 << 10

// Actor says who caused an event: Kind is "operator" (a person), "token" (an
// external agent; Name is its token's), "agent" (an agent step; Name is its
// task) or "auto" (the daemon, by its configured rules).
type Actor struct {
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
}

// String returns the kind and, when there is one, the name.
func (a Actor) String() string {
	if a.Name == "" {
		return a.Kind
	}
	return a.Kind + " " + a.Name
}

// Identity is who the daemon takes the caller for.
type Identity struct {
	Actor     Actor      `json:"actor"`
	Scope     string     `json:"scope"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// CreateTokenRequest names a new scoped token.
type CreateTokenRequest struct {
	Name string `json:"name"`
	// ExpiresIn is a Go duration such as "72h". Empty means 30 days.
	ExpiresIn string `json:"expires_in,omitempty"`
}

// Token describes a scoped token. It never holds the secret.
type Token struct {
	Name  string `json:"name"`
	Scope string `json:"scope"`
	State string `json:"state"` // active, expired or revoked
	// Path is the file with the secret, set only by [Client.CreateToken].
	Path      string     `json:"path,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt time.Time  `json:"expires_at"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
}

// WhoAmI returns the actor and scope of the credential the client sends.
func (c *Client) WhoAmI(ctx context.Context) (Identity, error) {
	return call[Identity](ctx, c, http.MethodGet, "/whoami", nil, 0)
}

// CreateToken creates a scoped token for an agent. The daemon writes its
// secret to the file at Path and never sends it.
func (c *Client) CreateToken(ctx context.Context, req CreateTokenRequest) (Token, error) {
	return call[Token](ctx, c, http.MethodPost, "/tokens", req, MaxCreateTokenBytes)
}

// TokenList is every scoped token, revoked and expired ones too.
type TokenList struct {
	Tokens []Token `json:"tokens"`
}

// ListTokens returns every scoped token, revoked and expired ones too.
func (c *Client) ListTokens(ctx context.Context) (TokenList, error) {
	return call[TokenList](ctx, c, http.MethodGet, "/tokens", nil, 0)
}

// RevokeToken ends a scoped token at once.
func (c *Client) RevokeToken(ctx context.Context, name string) (Acceptance, error) {
	path, err := resourcePath("tokens", name)
	if err != nil {
		return Acceptance{}, err
	}
	return call[Acceptance](ctx, c, http.MethodPost, path+"/revoke", nil, 0)
}
