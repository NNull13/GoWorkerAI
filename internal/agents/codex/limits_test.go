package codex

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/clitest"
)

const codexUsage = `{"id":2,"result":{"rateLimits":{},"rateLimitsByLimitId":{"codex":{"limitId":"codex","limitName":null,"primary":{"usedPercent":100,"windowDurationMins":300,"resetsAt":1798306324},"secondary":{"usedPercent":31,"windowDurationMins":10080,"resetsAt":1798850406},"credits":{"hasCredits":false,"unlimited":false,"balance":"0"},"planType":"plus","rateLimitReachedType":"rate_limit_reached"}}}}`

func TestCodexLimits(t *testing.T) {
	t.Setenv("CODEX_HOME", "/opt/codex-home")
	executable := filepath.Join(t.TempDir(), "codex")
	clitest.Write(t, executable, `[ "$*" = app-server ] && [ "$PWD" = "$HOME" ] && [ "$CODEX_HOME" = /opt/codex-home ] || exit 1
IFS= read -r line && [ "$line" = '`+strings.TrimSpace(initializeLimits)+`' ] || exit 2
printf '%s\n' '{"id":1,"result":{}}' '{"method":"account/updated","params":{}}'
IFS= read -r line && [ "$line" = '{"method":"initialized"}' ] || exit 3
IFS= read -r line && [ "$line" = '{"id":2,"method":"account/rateLimits/read"}' ] || exit 4
printf '%s\n' '`+strings.Replace(codexUsage, `}}}}`, `}},"accountId":"private-account"}}`, 1)+`'
if IFS= read -r line; then exit 5; fi
`)
	limits, err := Limits(t.Context(), executable)
	if err != nil || limits.Plan != "plus" || len(limits.Windows) != 2 {
		t.Fatalf("limits = %+v, %v", limits, err)
	}
	primary, secondary := limits.Windows[0], limits.Windows[1]
	if primary.Group != "" || primary.Minutes != 300 || primary.UsedPercent != 100 || primary.ResetsAt.Unix() != 1798306324 ||
		secondary.Minutes != 10080 || secondary.UsedPercent != 31 || secondary.ResetsAt.Unix() != 1798850406 {
		t.Fatalf("windows = %+v", limits.Windows)
	}
	body, err := json.Marshal(limits)
	if err != nil || strings.Contains(string(body), "private-account") {
		t.Fatalf("limits JSON = %s, %v", body, err)
	}
}

func TestParseCodexLimits(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, body string
		groups     []string
		wantErr    bool
	}{
		{name: "fallback and null", body: `{"id":2,"result":{"rateLimits":{"primary":null,"secondary":null}}}`},
		{name: "sorted groups without resets", body: `{"id":2,"result":{"rateLimitsByLimitId":{"z":{"limitName":"Last","primary":{"usedPercent":31}},"codex":{"limitName":"ignored","secondary":{"usedPercent":100}},"a":{"limitName":"First","primary":{"usedPercent":12}}}}}`, groups: []string{"First", "", "Last"}},
		{name: "error answer", body: `{"id":2,"error":{"message":"private error"}}`, wantErr: true},
		{name: "garbage", body: "garbage", wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseLimits([]byte(tt.body))
			if (err != nil) != tt.wantErr || len(got.Windows) != len(tt.groups) {
				t.Fatalf("limits = %+v, %v", got, err)
			}
			for i, w := range got.Windows {
				if w.Group != tt.groups[i] || !w.ResetsAt.IsZero() {
					t.Fatalf("window %d = %+v", i, w)
				}
			}
		})
	}
}

func TestCodexLimitsTimeoutClosesInput(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "codex")
	clitest.Write(t, executable, "while IFS= read -r line; do :; done")
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := Limits(ctx, executable); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("limits error = %v", err)
	}
}
