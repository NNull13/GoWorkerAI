package statedir

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseLogName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		file      string
		wantStep  string
		wantRound int
		wantOK    bool
	}{
		{"first run", "implement.log", "implement", 1, true},
		{"later round", "implement.2.log", "implement", 2, true},
		{"high round", "implement.12.log", "implement", 12, true},
		{"implicit check", "implement.check.log", "implement.check", 1, true},
		{"lint of a check", "implement.check.lint.2.log", "implement.check.lint", 2, true},
		{"dot with a low number is part of the step", "v1.0.log", "v1.0", 1, true},
		{"not a log", "implement.diff", "", 0, false},
		{"no step", ".log", "", 0, false},
		{"backup suffix", "implement.log.bak", "", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			step, round, ok := parseLogName(tt.file)
			if step != tt.wantStep || round != tt.wantRound || ok != tt.wantOK {
				t.Fatalf("parseLogName(%q) = %q, %d, %v; want %q, %d, %v", tt.file, step, round, ok, tt.wantStep, tt.wantRound, tt.wantOK)
			}
		})
	}
}

func TestFreshLogSkipsExistingLogs(t *testing.T) {
	dir := t.TempDir()
	if got := FreshLog(dir, "step"); got != filepath.Join(dir, "step.log") {
		t.Fatalf("first = %s", got)
	}
	for _, name := range []string{"step.log", "step.2.log"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := FreshLog(dir, "step"); got != filepath.Join(dir, "step.3.log") {
		t.Fatalf("next = %s", got)
	}
}
