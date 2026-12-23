package cli

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
)

// versionText says which goworker this binary is, from what the Go toolchain
// recorded when it built it.
func versionText(info *debug.BuildInfo) string {
	version, commit := "(devel)", "unknown"
	if info != nil {
		if info.Main.Version != "" {
			version = info.Main.Version
		}
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				commit = setting.Value[:min(12, len(setting.Value))]
			}
		}
	}
	return fmt.Sprintf("goworker %s (commit %s, %s, %s/%s)",
		strings.TrimPrefix(version, "v"), commit, runtime.Version(), runtime.GOOS, runtime.GOARCH)
}
