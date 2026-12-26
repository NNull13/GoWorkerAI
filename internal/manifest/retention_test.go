package manifest

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows/authority"
)

func TestRetentionValidate(t *testing.T) {
	tests := []struct {
		name     string
		retain   Retention
		wantCode string
		wantPath string
	}{
		{"valid", Retention{MaxAge: new("720h"), MaxBytes: new(1 << 20)}, "", ""},
		{"zero turns it off", Retention{MaxAge: new("0s"), MaxBytes: new(0)}, "", ""},
		{"empty age", Retention{MaxAge: new("")}, CodeInvalidDuration, "retention.max_age"},
		{"malformed age", Retention{MaxAge: new("a month")}, CodeInvalidDuration, "retention.max_age"},
		{"negative age", Retention{MaxAge: new("-1h")}, CodeInvalidDuration, "retention.max_age"},
		{"negative bytes", Retention{MaxBytes: new(-1)}, CodeInvalidValue, "retention.max_bytes"},
		{"negative build cache", Retention{BuildCacheMaxBytes: new(-1)}, CodeInvalidValue, "retention.build_cache_max_bytes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := validConfig()
			c.Retention = &tt.retain
			err := c.Validate(testAdapters)
			if tt.wantCode == "" {
				if err != nil {
					t.Fatalf("Validate: %v", err)
				}
				return
			}
			requireCodeAt(t, err, tt.wantCode, tt.wantPath)
		})
	}
}

func TestRetentionCatalog(t *testing.T) {
	tests := []struct {
		name   string
		retain *Retention
		want   workflows.Retention
	}{
		{"omitted takes the defaults", nil, workflows.Retention{MaxAge: 720 * time.Hour, MaxBytes: 5368709120, BuildCacheMaxBytes: 2 << 30}},
		{"empty block takes the defaults", &Retention{}, workflows.Retention{MaxAge: 720 * time.Hour, MaxBytes: 5368709120, BuildCacheMaxBytes: 2 << 30}},
		{"age only keeps the default budget", &Retention{MaxAge: new("24h")}, workflows.Retention{MaxAge: 24 * time.Hour, MaxBytes: 5368709120, BuildCacheMaxBytes: 2 << 30}},
		{"bytes only keeps the default age", &Retention{MaxBytes: new(100)}, workflows.Retention{MaxAge: 720 * time.Hour, MaxBytes: 100, BuildCacheMaxBytes: 2 << 30}},
		{"build cache limit", &Retention{BuildCacheMaxBytes: new(10)}, workflows.Retention{MaxAge: 720 * time.Hour, MaxBytes: 5368709120, BuildCacheMaxBytes: 10}},
		{"zero for both", &Retention{MaxAge: new("0s"), MaxBytes: new(0), BuildCacheMaxBytes: new(0)}, workflows.Retention{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := validConfig()
			c.Retention = tt.retain
			cat, _, err := ParseSnapshot(mustCanonical(t, c), testAdapters)
			if err != nil {
				t.Fatal(err)
			}
			if cat.Retention != tt.want {
				t.Fatalf("Retention = %+v, want %+v", cat.Retention, tt.want)
			}
		})
	}
}

func TestRetentionCanonicalForm(t *testing.T) {
	omitted := mustCanonical(t, validConfig())
	if bytes.Contains(omitted, []byte("retention")) {
		t.Fatalf("canonical form without retention contains it: %s", omitted)
	}
	c := validConfig()
	c.Retention = &Retention{MaxAge: new("720h"), MaxBytes: new(0)}
	data := mustCanonical(t, c)
	if want := `"retention":{"max_age":"720h0m0s","max_bytes":0}`; !strings.Contains(string(data), want) {
		t.Fatalf("canonical form lacks %s: %s", want, data)
	}
	if again := mustCanonical(t, c); !bytes.Equal(again, data) {
		t.Fatalf("canonical form is not stable: %s != %s", again, data)
	}
}

func TestRetentionStaysOutOfAuthority(t *testing.T) {
	base, _, err := ParseSnapshot(mustCanonical(t, validConfig()), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	c := validConfig()
	c.Retention = &Retention{MaxAge: new("1h"), MaxBytes: new(1)}
	next, _, err := ParseSnapshot(mustCanonical(t, c), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	if changes := authority.Changes(base, next); len(changes) != 0 {
		t.Fatalf("retention changed authority: %v", changes)
	}
	before, _ := authority.Of(base, "backend", "fix")
	after, _ := authority.Of(next, "backend", "fix")
	if before == "" || before != after {
		t.Fatalf("authority hash changed with retention: %q != %q", before, after)
	}
}
