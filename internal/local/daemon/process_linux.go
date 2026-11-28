//go:build linux

package daemon

import (
	"fmt"
	"os"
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
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/statm")
	if err != nil {
		return 0, fmt.Errorf("read process resident memory: %w", err)
	}

	fields := strings.Fields(string(data))
	if len(fields) < 2 {
		return 0, fmt.Errorf("parse process resident memory: statm has %d fields", len(fields))
	}

	pages, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse process resident memory: %w", err)
	}

	pageSize := uint64(os.Getpagesize()) //nolint:gosec // os.Getpagesize returns a positive int.

	return pages * pageSize, nil
}
