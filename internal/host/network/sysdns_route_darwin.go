package network

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

var dnsRouteSequence atomic.Int32

func resolverInterface(ctx context.Context, address netip.Addr) (*net.Interface, error) {
	if zone := address.Zone(); zone != "" {
		iface, err := net.InterfaceByName(zone)
		if index, parseErr := strconv.Atoi(zone); parseErr == nil {
			iface, err = net.InterfaceByIndex(index)
		}

		if err != nil {
			return nil, fmt.Errorf("find DNS zone %s: %w", zone, err)
		}

		return iface, nil
	}

	fd, err := unix.Socket(unix.AF_ROUTE, unix.SOCK_RAW, unix.AF_UNSPEC)
	if err != nil {
		return nil, fmt.Errorf("open DNS route socket: %w", err)
	}
	defer func() { _ = unix.Close(fd) }()

	if err := unix.SetsockoptTimeval(
		fd,
		unix.SOL_SOCKET,
		unix.SO_RCVTIMEO,
		&unix.Timeval{Sec: 0, Usec: 100000},
	); err != nil {
		return nil, fmt.Errorf("set route timeout: %w", err)
	}

	request := &route.RouteMessage{
		Version: unix.RTM_VERSION,
		Index:   0,
		Err:     nil,
		Type:    unix.RTM_GET,
		Flags:   unix.RTF_UP | unix.RTF_HOST,
		ID:      uintptr(os.Getpid()),
		Seq:     int(dnsRouteSequence.Add(1)),
		Addrs:   make([]route.Addr, unix.RTAX_MAX),
	}
	if address.Is4() {
		request.Addrs[unix.RTAX_DST] = &route.Inet4Addr{IP: address.As4()}
	} else {
		request.Addrs[unix.RTAX_DST] = &route.Inet6Addr{IP: address.As16(), ZoneID: 0}
	}

	request.Addrs[unix.RTAX_IFP] = &route.LinkAddr{}

	wire, err := request.Marshal()
	if err != nil {
		return nil, fmt.Errorf("marshal DNS route query: %w", err)
	}

	if _, err := unix.Write(fd, wire); err != nil {
		return nil, fmt.Errorf("query DNS route: %w", err)
	}

	return routeReplyInterface(ctx, request, func(buffer []byte) (int, error) { return unix.Read(fd, buffer) })
}

func routeReplyInterface(
	ctx context.Context,
	request *route.RouteMessage,
	read func([]byte) (int, error),
) (*net.Interface, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()

	buffer := make([]byte, 8192)

	for {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("read DNS route: %w", err)
		}

		n, err := read(buffer)
		if errors.Is(err, unix.EINTR) || errors.Is(err, unix.EAGAIN) {
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("read DNS route: %w", err)
		}

		messages, err := route.ParseRIB(unix.NET_RT_DUMP, buffer[:n])
		if err != nil {
			return nil, fmt.Errorf("parse DNS route: %w", err)
		}

		for _, message := range messages {
			reply, ok := message.(*route.RouteMessage)
			if !ok || reply.ID != request.ID || reply.Seq != request.Seq {
				continue
			}

			if reply.Err != nil {
				return nil, fmt.Errorf("resolve DNS route: %w", reply.Err)
			}

			iface, err := net.InterfaceByIndex(reply.Index)
			if err != nil {
				return nil, fmt.Errorf("find DNS interface: %w", err)
			}

			return iface, nil
		}
	}
}

func bindDNSInterface(dialer *net.Dialer, index int) {
	if index == 0 {
		return
	}

	previous := dialer.Control
	dialer.Control = func(network, address string, raw syscall.RawConn) error {
		if previous != nil {
			if err := previous(network, address, raw); err != nil {
				return err
			}
		}

		level, option := unix.IPPROTO_IP, unix.IP_BOUND_IF
		if strings.HasSuffix(network, "6") {
			level, option = unix.IPPROTO_IPV6, unix.IPV6_BOUND_IF
		}

		var bindErr error

		if err := raw.Control(
			func(fd uintptr) { bindErr = unix.SetsockoptInt(int(fd), level, option, index) },
		); err != nil {
			return fmt.Errorf("control DNS socket: %w", err)
		}

		if bindErr != nil {
			return fmt.Errorf("bind DNS interface %d: %w", index, bindErr)
		}

		return nil
	}
}

func completeDNSRoutes(state *dnsSnapshot, lookup func(netip.Addr) (*net.Interface, error)) error {
	scopes := append([]*dnsScope{&state.Default}, make([]*dnsScope, len(state.Split))...)
	for i := range state.Split {
		scopes[i+1] = &state.Split[i]
	}

	for i, scope := range scopes {
		if len(scope.Servers) == 0 {
			continue
		}

		if scope.IfIndex != 0 && i != 0 {
			continue
		}

		iface, err := firstRoutedResolver(scope, lookup)
		if err != nil {
			return err
		}

		scope.IfIndex = iface.Index
		if i == 0 {
			state.VPNDefault = strings.HasPrefix(iface.Name, "utun") || strings.HasPrefix(iface.Name, "ppp") ||
				strings.HasPrefix(iface.Name, "ipsec")
		}
	}

	return nil
}

func firstRoutedResolver(scope *dnsScope, lookup func(netip.Addr) (*net.Interface, error)) (*net.Interface, error) {
	var routeErr error

	for index, server := range scope.Servers {
		iface, err := lookup(server.Addr())
		if err != nil {
			routeErr = errors.Join(routeErr, fmt.Errorf("route to DNS server %s: %w", server, err))
			continue
		}

		scope.Servers[0], scope.Servers[index] = scope.Servers[index], scope.Servers[0]

		return iface, nil
	}

	return nil, routeErr
}
