package process

import (
	"fmt"
	"os"
	"strings"
)

// startedAt tells the process pid from any other that has the same number. The
// kernel counts from the last boot, so the text also names the boot.
func startedAt(pid int) (string, error) {
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", err
	}
	// The name, in parentheses, may hold spaces and parentheses. The start time
	// is field 22, and field 3 comes right after the name.
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	if len(fields) < 20 {
		return "", fmt.Errorf("process: unexpected content of /proc/%d/stat", pid)
	}
	return strings.TrimSpace(string(boot)) + " " + fields[19], nil
}
