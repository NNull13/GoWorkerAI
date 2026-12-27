package process

import (
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// startedAt tells the process pid from any other that has the same number. The
// environment is fixed because ps writes the date for a locale and time zone.
func startedAt(pid int) (string, error) {
	ps := exec.Command("/bin/ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	ps.Env = []string{"LC_ALL=C", "TZ=UTC"}
	out, err := ps.Output()
	return strings.TrimSpace(string(out)), err
}

// startTime returns when the process pid started, rounded down to the second.
func startTime(pid int) (time.Time, error) {
	started, err := startedAt(pid)
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.ANSIC, started)
}
