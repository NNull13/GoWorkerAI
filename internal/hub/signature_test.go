package hub

import (
	"crypto/sha256"
	"encoding/hex"
)

// testSignature is a well-formed request signature for tests that call the store directly.
const testSignature = "0000000000000000000000000000000000000000000000000000000000000000"

// testHash returns a well-formed subject hash for test approvals.
func testHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
