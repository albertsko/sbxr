package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"

	"github.com/miekg/dns"
	"golang.org/x/sys/unix"
)

func hypervisorCheck(_ context.Context) diagnosis {
	return check("hypervisor", checkKVM(), "Enable KVM and grant your user read and write access to /dev/kvm.")
}

func checkKVM() error {
	device, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("access KVM: %w", err)
	}
	defer func() { _ = device.Close() }()

	// Linux uapi/linux/kvm.h: KVM_GET_API_VERSION = _IO(0xAE, 0x00).
	const getAPIVersion, apiVersion = 0xae00, 12

	version, err := unix.IoctlRetInt(int(device.Fd()), getAPIVersion)
	if err != nil {
		return fmt.Errorf("query KVM API version: %w", err)
	}

	if version != apiVersion {
		return fmt.Errorf("KVM API version %d, expected %d", version, apiVersion)
	}

	return nil
}

func hostDNS(_ context.Context) error {
	file, err := os.OpenFile("/etc/resolv.conf", os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("read DNS configuration: %w", err)
	}
	defer func() { _ = file.Close() }()

	return checkResolvConf(io.LimitReader(file, 64<<10))
}

func checkResolvConf(r io.Reader) error {
	conf, err := dns.ClientConfigFromReader(r)
	if err != nil {
		return fmt.Errorf("parse /etc/resolv.conf: %w", err)
	}

	if len(conf.Servers) == 0 {
		return errors.New("no nameservers in /etc/resolv.conf")
	}

	if _, err := netip.ParseAddr(conf.Servers[0]); err != nil {
		return fmt.Errorf("invalid first nameserver in /etc/resolv.conf: %w", err)
	}

	return nil
}

func socketPeerPID(fd int) int {
	cred, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil {
		return 0
	}

	return int(cred.Pid)
}
