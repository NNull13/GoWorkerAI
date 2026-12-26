package webhook

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/triggering"
)

// maxClockSkew is how far the signed time of a request may be from now.
const maxClockSkew = 5 * time.Minute

type proofKind int

const (
	proofNone proofKind = iota
	// proofKey is the key itself, in Authorization: Bearer.
	proofKey
	// proofStandard is the signature of Standard Webhooks over the ID, the time and the body.
	proofStandard
	// proofGitHub is the signature that GitHub and others send, over the body.
	proofGitHub
)

// proof is how a sender shows that it has the key.
type proof struct {
	kind       proofKind
	secret     string
	signatures []string
	id, time   string
}

func proofOf(header http.Header) proof {
	if key, ok := strings.CutPrefix(header.Get("Authorization"), "Bearer "); ok {
		return proof{kind: proofKey, secret: strings.TrimSpace(key)}
	}
	if signed := header.Get("webhook-signature"); signed != "" {
		p := proof{kind: proofStandard, id: header.Get("webhook-id"), time: header.Get("webhook-timestamp")}
		// A sender may sign with several keys and in several ways.
		for signature := range strings.FieldsSeq(signed) {
			if value, ok := strings.CutPrefix(signature, "v1,"); ok {
				p.signatures = append(p.signatures, value)
			}
		}
		return p
	}
	if signed, ok := strings.CutPrefix(header.Get("X-Hub-Signature-256"), "sha256="); ok {
		return proof{kind: proofGitHub, signatures: []string{strings.ToLower(signed)}}
	}
	return proof{}
}

// matches reports whether the proof was made with the key. An empty key, the
// one of a trigger that has none, matches nothing.
func (p proof) matches(key string, body []byte) bool {
	if key == "" {
		return false
	}
	switch p.kind {
	case proofKey:
		return subtle.ConstantTimeCompare([]byte(p.secret), []byte(key)) == 1
	case proofStandard:
		secret, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(key, triggering.WebhookKeyPrefix))
		if err != nil || p.id == "" {
			return false
		}
		return p.signed(base64.StdEncoding.EncodeToString(sign(secret, []byte(p.id+"."+p.time+"."), body)))
	case proofGitHub:
		return p.signed(hex.EncodeToString(sign([]byte(key), body)))
	default:
		return false
	}
}

func (p proof) signed(want string) bool {
	found := 0
	for _, signature := range p.signatures {
		found |= subtle.ConstantTimeCompare([]byte(signature), []byte(want))
	}
	return found == 1
}

// timely reports whether a request that signs its time is recent.
func (p proof) timely(now time.Time) bool {
	if p.kind != proofStandard {
		return true
	}
	seconds, err := strconv.ParseInt(p.time, 10, 64)
	return err == nil && now.Sub(time.Unix(seconds, 0)).Abs() <= maxClockSkew
}

// itemKey names the request, so sending it again starts nothing. What names it
// is covered by the signature when there is one.
func (p proof) itemKey(header http.Header, body []byte) string {
	switch p.kind {
	case proofStandard:
		return hashed("id", []byte(p.id))
	case proofGitHub:
		return hashed("body", body)
	}
	if key := header.Get("Idempotency-Key"); key != "" {
		return hashed("key", []byte(key))
	}
	return strings.ToLower(rand.Text())
}

func hashed(kind string, value []byte) string {
	sum := sha256.Sum256(append([]byte(kind+":"), value...))
	return hex.EncodeToString(sum[:20])
}

func sign(key []byte, parts ...[]byte) []byte {
	mac := hmac.New(sha256.New, key)
	for _, part := range parts {
		mac.Write(part)
	}
	return mac.Sum(nil)
}
