package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

// Test seams for the approve and deliver prompts.
var (
	promptIn    io.Reader = os.Stdin
	promptIsTTY           = stdinIsTerminal
	promptOut   io.Writer = os.Stderr
)

// stdinIsTerminal reports whether stdin is an interactive terminal: a
// character device other than /dev/null.
func stdinIsTerminal() bool {
	in, err := os.Stdin.Stat()
	if err != nil || in.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err != nil || !os.SameFile(in, null)
}

// readPassword reads one line of stdin. On a terminal it asks for it and hides
// what the person types.
func readPassword() (string, error) {
	if promptIsTTY() {
		fmt.Fprint(promptOut, "Password of the mailbox: ")
		if err := terminalEcho("-echo"); err != nil {
			return "", fmt.Errorf("hide the password: %w", err)
		}
		defer func() {
			_ = terminalEcho("echo")
			fmt.Fprintln(promptOut)
		}()
	}
	line, err := bufio.NewReader(io.LimitReader(promptIn, 1<<10)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	if line = strings.TrimSpace(line); line == "" {
		return "", errors.New("write the password on stdin")
	}
	return line, nil
}

func terminalEcho(mode string) error {
	cmd := exec.Command("stty", mode)
	cmd.Stdin = os.Stdin
	return cmd.Run()
}
