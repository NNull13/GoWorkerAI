// Package guide has the page that a person gives to an AI agent so that it can
// use GoWorkerAI for them.
package guide

import (
	_ "embed"
	"os"
	"path/filepath"
	"strings"
)

// page is the same for everybody, and never holds a key or a token.
//
//go:embed AGENT_GUIDE.md
var page string

// firstSection is where Text writes about the computer.
const firstSection = "## What it is\n"

// Install is what an agent cannot know about one computer. An empty field is
// left out of the guide.
type Install struct {
	// Program is the path of the goworker command.
	Program string
	// StateDir is the state directory of the daemon.
	StateDir string
}

// Text returns the guide for the computer of install.
func Text(install Install) string {
	var here []string
	if install.Program != "" {
		here = append(here, "GoWorkerAI is installed, so skip step 2. The command is `"+shellQuote(install.Program)+"`. Write that in place of `goworker` when the shell does not find `goworker`.")
	}
	if install.StateDir != "" && install.StateDir != usualStateDir() {
		here = append(here, "The state directory is not the usual one. Name it in every command: `goworker --state-dir "+shellQuote(install.StateDir)+" status`.")
	}
	if len(here) == 0 {
		return page
	}
	section := "## On this computer\n\n" + strings.Join(here, "\n\n") + "\n\n"
	return strings.Replace(page, firstSection, section+firstSection, 1)
}

// usualStateDir is the one that goworker uses when nobody names another. The
// environment of this process may, and the shell of the agent does not see it.
func usualStateDir() string {
	base, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(base, "goworker")
}

func shellQuote(s string) string {
	if strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@%+=:,./-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
