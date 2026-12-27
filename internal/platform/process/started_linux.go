package process

import (
	"fmt"
	"os"
	"strings"
	"time"
)

// tick is the unit of the start times in /proc, the same on every architecture
// that Go supports.
const tick = 10 * time.Millisecond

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

// startTime returns when the process pid started. The kernel counts from the
// last boot, so the time follows a clock that is set later.
func startTime(pid int) (time.Time, error) {
	started, err := startedAt(pid)
	if err != nil {
		return time.Time{}, err
	}
	var boot string
	var ticks int64
	if _, err := fmt.Sscan(started, &boot, &ticks); err != nil {
		return time.Time{}, fmt.Errorf("process: start of %d: %w", pid, err)
	}
	now := time.Now()
	data, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return time.Time{}, err
	}
	var uptime float64
	if _, err := fmt.Sscan(string(data), &uptime); err != nil {
		return time.Time{}, fmt.Errorf("process: /proc/uptime: %w", err)
	}
	sinceBoot := time.Duration(uptime * float64(time.Second))
	return now.Add(time.Duration(ticks)*tick - sinceBoot), nil
}
