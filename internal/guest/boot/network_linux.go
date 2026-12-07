package boot

import (
	"fmt"
	"net"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

func configureNetwork() error {
	loopback, err := netlink.LinkByName("lo")
	if err != nil {
		return fmt.Errorf("find loopback: %w", err)
	}

	if err := netlink.LinkSetUp(loopback); err != nil {
		return fmt.Errorf("enable loopback: %w", err)
	}

	link, err := netlink.LinkByName("eth0")
	if err != nil {
		return fmt.Errorf("find guest interface: %w", err)
	}

	if err := netlink.LinkSetMTU(link, guestapi.NetworkMTU); err != nil {
		return fmt.Errorf("set guest MTU: %w", err)
	}

	if err := netlink.LinkSetUp(link); err != nil {
		return fmt.Errorf("enable guest interface: %w", err)
	}

	for _, prefix := range []string{guestapi.GuestIPv4Prefix, guestapi.GuestIPv6Prefix} {
		address, err := netlink.ParseAddr(prefix)
		if err != nil {
			return fmt.Errorf("parse guest address: %w", err)
		}

		address.Flags = unix.IFA_F_NODAD
		if err := netlink.AddrAdd(link, address); err != nil {
			return fmt.Errorf("set guest address: %w", err)
		}
	}

	for _, gateway := range []string{guestapi.GatewayIPv4, guestapi.GatewayIPv6} {
		//nolint:exhaustruct_v5 // The kernel fills default route attributes.
		route := netlink.Route{LinkIndex: link.Attrs().Index, Gw: net.ParseIP(gateway)}
		if err := netlink.RouteAdd(&route); err != nil {
			return fmt.Errorf("set guest default route: %w", err)
		}
	}

	return nil
}
