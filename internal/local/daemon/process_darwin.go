//go:build darwin

package daemon

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

func childProcessAttributes() *syscall.SysProcAttr {
	attributes := &syscall.SysProcAttr{}
	attributes.Setpgid = true

	return attributes
}

func processResidentMemory(pid int) (uint64, error) {
	//nolint:gosec // /bin/ps and the decimal PID are trusted.
	output, err := exec.CommandContext(context.Background(), "/bin/ps", "-o", "rss=", "-p", strconv.Itoa(pid)).
		Output()
	if err != nil {
		return 0, fmt.Errorf("read process resident memory: %w", err)
	}

	kibibytes, err := strconv.ParseUint(strings.TrimSpace(string(output)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse process resident memory: %w", err)
	}

	return kibibytes << 10, nil
}
