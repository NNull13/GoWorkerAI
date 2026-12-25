package webhook

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/triggering"
)

// The keys and signatures come from other implementations: the example of the
// GitHub documentation, and Python for Standard Webhooks.
const (
	standardKey       = "whsec_AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="
	standardBody      = `{"title":"Invoice 7"}`
	standardTime      = 1798113600
	standardSignature = "v1,yhtejeAx8gFuTZ8cArY+mGyXMEoh69AVBcdeAb//hOM="

	gitHubKey       = "It's a Secret to Everybody"
	gitHubBody      = "Hello, World!"
	gitHubSignature = "sha256=757107ea0eb2509fc211221cce984b8a37570b6d7586c22c46f4379c8b043e17"
)

func standardHeader(change ...string) http.Header {
	header := http.Header{}
	for _, pair := range [][2]string{{"webhook-id", "msg_1"}, {"webhook-timestamp", "1798113600"}, {"webhook-signature", standardSignature}} {
		header.Set(pair[0], pair[1])
	}
	for i := 0; i+1 < len(change); i += 2 {
		header.Set(change[i], change[i+1])
	}
	return header
}

func TestProofMatchesOnlyItsKeyAndBody(t *testing.T) {
	t.Parallel()
	plain := func(value string) http.Header { return http.Header{"Authorization": {value}} }
	gitHub := func(value string) http.Header { return http.Header{"X-Hub-Signature-256": {value}} }
	secret, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(standardKey, triggering.WebhookKeyPrefix))
	if err != nil {
		t.Fatal(err)
	}
	noID := "v1," + base64.StdEncoding.EncodeToString(sign(secret, []byte(".1798113600."+standardBody)))
	for _, tt := range []struct {
		name      string
		header    http.Header
		key, body string
		want      bool
	}{
		{"key", plain("Bearer " + standardKey), standardKey, "any", true},
		{"another key", plain("Bearer " + gitHubKey), standardKey, "any", false},
		{"no key made yet", plain("Bearer "), "", "any", false},
		{"another scheme", plain("Basic " + standardKey), standardKey, "any", false},
		{"standard", standardHeader(), standardKey, standardBody, true},
		{"standard among others", standardHeader("webhook-signature", "v2a,abc v1,bad "+standardSignature), standardKey, standardBody, true},
		{"standard, other body", standardHeader(), standardKey, standardBody + " ", false},
		{"standard, other ID", standardHeader("webhook-id", "msg_2"), standardKey, standardBody, false},
		{"standard, other time", standardHeader("webhook-timestamp", "1798113601"), standardKey, standardBody, false},
		{"standard without its ID", standardHeader("webhook-id", "", "webhook-signature", noID), standardKey, standardBody, false},
		{"standard, version unknown", standardHeader("webhook-signature", "v9"+standardSignature[2:]), standardKey, standardBody, false},
		{"standard, no key made yet", standardHeader(), "", standardBody, false},
		{"GitHub", gitHub(gitHubSignature), gitHubKey, gitHubBody, true},
		{"GitHub, other body", gitHub(gitHubSignature), gitHubKey, "Hello", false},
		{"GitHub, empty", gitHub("sha256="), gitHubKey, gitHubBody, false},
		{"nothing", http.Header{}, standardKey, standardBody, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := proofOf(tt.header).matches(tt.key, []byte(tt.body)); got != tt.want {
				t.Fatalf("matches = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestProofTime(t *testing.T) {
	t.Parallel()
	signed := time.Unix(standardTime, 0)
	for _, tt := range []struct {
		name   string
		header http.Header
		now    time.Time
		want   bool
	}{
		{"now", standardHeader(), signed, true},
		{"a slow clock", standardHeader(), signed.Add(-maxClockSkew), true},
		{"old", standardHeader(), signed.Add(maxClockSkew + time.Second), false},
		{"from the future", standardHeader(), signed.Add(-maxClockSkew - time.Second), false},
		{"not a time", standardHeader("webhook-timestamp", "soon"), signed, false},
		{"GitHub signs none", http.Header{"X-Hub-Signature-256": {gitHubSignature}}, signed.Add(time.Hour), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := proofOf(tt.header).timely(tt.now); got != tt.want {
				t.Fatalf("timely = %t, want %t", got, tt.want)
			}
		})
	}
}
