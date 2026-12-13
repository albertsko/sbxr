package resolver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"time"

	"github.com/miekg/dns"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

func discover(ctx context.Context) (routes, error) {
	conf, err := dns.ClientConfigFromFile("/etc/resolv.conf")
	if err != nil {
		return routes{}, fmt.Errorf("read host DNS configuration: %w", err)
	}

	table, err := resolvConf(conf)
	if err != nil {
		return table, err
	}

	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	domainCmd := exec.CommandContext(ctx, "/usr/bin/resolvectl", "domain")
	domainCmd.Env = []string{"LC_ALL=C"}

	domains, err := domainCmd.Output()
	if err != nil {
		return table, fmt.Errorf("read systemd-resolved domains: %w", err)
	}

	serverCmd := exec.CommandContext(ctx, "/usr/bin/resolvectl", "dns")
	serverCmd.Env = domainCmd.Env

	servers, err := serverCmd.Output()
	if err != nil {
		return table, fmt.Errorf("read systemd-resolved servers: %w", err)
	}

	if err := table.resolvedDomains(string(domains), string(servers)); err != nil {
		return table, err
	}

	// Ask the kernel for the effective route, including policy rules and VPN /1s.
	handle, err := netlink.NewHandle(unix.NETLINK_ROUTE)
	if err != nil {
		return table, fmt.Errorf("open route socket: %w", err)
	}
	defer handle.Close()

	if err := handle.SetSocketTimeout(250 * time.Millisecond); err != nil {
		return table, fmt.Errorf("bound route lookup: %w", err)
	}

	paths, err := handle.RouteGet(net.IPv4(1, 1, 1, 2))
	if err != nil {
		return table, fmt.Errorf("read Linux default route: %w", err)
	}

	if len(paths) != 1 || paths[0].LinkIndex <= 0 {
		return table, errors.New("missing or ambiguous Linux default interface")
	}

	link, err := handle.LinkByIndex(paths[0].LinkIndex)
	if err != nil {
		return table, fmt.Errorf("read Linux default interface: %w", err)
	}

	table.iface = link.Attrs().Name
	table.vpn = vpnLink(link.Type())

	return table, nil
}
