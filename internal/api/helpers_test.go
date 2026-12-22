package api

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
)

// testSignature is a well-formed request signature for tests that call the store directly.
const testSignature = "0000000000000000000000000000000000000000000000000000000000000000"

// testOperatorToken is the operator token handlers under test require on mutations.
const testOperatorToken = "test-operator-token"

// operatorRequest builds a request that carries the operator token.
func operatorRequest(method, target string, body io.Reader) *http.Request {
	r := httptest.NewRequest(method, target, body)
	r.Header.Set("Authorization", "Bearer "+testOperatorToken)
	return r
}

func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}
