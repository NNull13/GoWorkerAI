package client

import (
	"fmt"
	"os"
	"path/filepath"
)

// StateDirEnv names the environment variable that overrides the default state directory.
const StateDirEnv = "GOWORKER_STATE_DIR"

// OperatorTokenFileEnv names the environment variable with the path of the
// token file that the goworker command uses instead of operator.token.
const OperatorTokenFileEnv = "GOWORKER_OPERATOR_TOKEN_FILE"

// DefaultStateDir returns the absolute daemon state directory. It honors
// GOWORKER_STATE_DIR and otherwise uses the user configuration directory.
func DefaultStateDir() (string, error) {
	dir := os.Getenv(StateDirEnv)
	if dir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return "", fmt.Errorf("locate state directory: %w", err)
		}
		dir = filepath.Join(base, "goworker")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve state directory: %w", err)
	}
	return abs, nil
}

// SocketPath returns the control socket of the daemon that owns stateDir.
func SocketPath(stateDir string) string { return filepath.Join(stateDir, "hub.sock") }

// OperatorTokenPath returns the file holding the operator token of the daemon
// that owns stateDir. The daemon writes a new token with mode 0600 at every
// start and requires it on every route that changes state.
func OperatorTokenPath(stateDir string) string { return filepath.Join(stateDir, "operator.token") }
