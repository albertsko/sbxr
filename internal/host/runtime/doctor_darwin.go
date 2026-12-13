package runtime

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"

	"golang.org/x/sys/unix"
)

func hypervisorCheck(ctx context.Context) diagnosis {
	hv, err := exec.CommandContext(ctx, "/usr/sbin/sysctl", "-n", "kern.hv_support").Output()
	if err == nil && (runtime.GOARCH != "arm64" || strings.TrimSpace(string(hv)) != "1") {
		err = errors.New("hardware virtualization unavailable")
	}

	return check("hypervisor", err, "Use an Apple silicon Mac with virtualization enabled.")
}

func hostDNS(ctx context.Context) error {
	dns, err := exec.CommandContext(ctx, "/usr/sbin/scutil", "--dns").Output()
	if err != nil {
		return fmt.Errorf("query DNS configuration: %w", err)
	}

	if !strings.Contains(string(dns), "nameserver[") {
		return errors.New("no DNS nameservers configured")
	}

	return nil
}

func socketPeerPID(fd int) int {
	pid, _ := unix.GetsockoptInt(fd, unix.SOL_LOCAL, unix.LOCAL_PEERPID)

	return pid
}
