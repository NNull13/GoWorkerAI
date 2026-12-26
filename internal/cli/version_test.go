package cli

import (
	"runtime/debug"
	"strings"
	"testing"
)

func TestVersionText(t *testing.T) {
	t.Parallel()
	const commit = "0123456789abcdef0123456789abcdef01234567"
	tests := []struct {
		name string
		info *debug.BuildInfo
		want string
	}{
		{"release", &debug.BuildInfo{
			Main:     debug.Module{Version: "v2.0.0"},
			Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: commit}},
		}, "goworker 2.0.0 (commit 0123456789ab, "},
		{"built without git", &debug.BuildInfo{}, "goworker (devel) (commit unknown, "},
		{"no build information", nil, "goworker (devel) (commit unknown, "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := versionText(tt.info); !strings.HasPrefix(got, tt.want) {
				t.Fatalf("version = %q, want it to start with %q", got, tt.want)
			}
		})
	}
}
