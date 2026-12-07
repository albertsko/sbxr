package network

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

const (
	resolvedService = "org.freedesktop.resolve1"
	resolvedManager = "org.freedesktop.resolve1.Manager"
	resolvedPath    = dbus.ObjectPath("/org/freedesktop/resolve1")
)

type linuxDNSSource struct {
	published   func() dnsSnapshot
	routeSocket func() (int, error)
	readRoute   func(int, []byte) (int, error)
	connect     func(context.Context) (*dbus.Conn, error)
	path        string
	lookup      func(netip.Addr) (netlink.Link, error)
}

func (source linuxDNSSource) read(ctx context.Context) (dnsSnapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	connection, err := source.connect(ctx)
	if err != nil {
		return dnsSnapshot{}, fmt.Errorf("connect to DNS system bus: %w", err)
	}

	defer func() { _ = connection.Close() }()

	return source.readConnection(ctx, connection)
}

func (source linuxDNSSource) readConnection(ctx context.Context, connection *dbus.Conn) (dnsSnapshot, error) {
	var owned bool
	if err := connection.BusObject().
		CallWithContext(ctx, "org.freedesktop.DBus.NameHasOwner", 0, resolvedService).
		Store(&owned); err != nil {
		return dnsSnapshot{}, fmt.Errorf("check resolved owner: %w", err)
	}

	if !owned {
		state, err := readLinuxResolvConf(source.path)
		if err != nil {
			return dnsSnapshot{}, err
		}

		if len(state.Default.Servers) > 0 {
			iface, err := source.lookup(state.Default.Servers[0].Addr())
			if err != nil {
				return dnsSnapshot{}, fmt.Errorf("route to fallback DNS: %w", err)
			}

			state.Default.IfIndex = iface.Attrs().Index
			state.VPNDefault = linuxVPNInterface(iface)
		}

		return state, nil
	}

	var properties map[string]dbus.Variant

	err := connection.Object(resolvedService, resolvedPath).CallWithContext(ctx,
		"org.freedesktop.DBus.Properties.GetAll", 0, resolvedManager).Store(&properties)
	if err != nil {
		return dnsSnapshot{}, fmt.Errorf("read resolved properties: %w", err)
	}

	var domains []struct {
		Index     int32
		Domain    string
		RouteOnly bool
	}

	value, found := properties["Domains"]
	if !found {
		return dnsSnapshot{}, fmt.Errorf("resolved Domains property missing")
	}

	if err := value.Store(&domains); err != nil {
		return dnsSnapshot{}, fmt.Errorf("decode resolved Domains: %w", err)
	}

	slices.SortFunc(domains, func(a, b struct {
		Index     int32
		Domain    string
		RouteOnly bool
	},
	) int {
		if order := cmp.Compare(a.Index, b.Index); order != 0 {
			return order
		}

		if order := strings.Compare(a.Domain, b.Domain); order != 0 {
			return order
		}

		if a.RouteOnly == b.RouteOnly {
			return 0
		}

		if a.RouteOnly {
			return 1
		}

		return -1
	})
	domains = slices.Compact(domains)
	state := dnsSnapshot{}

	identity, err := resolvedSourceIdentity(properties)
	if err != nil {
		return dnsSnapshot{}, err
	}

	state.SourceIdentity = identity

	state.Default.Servers = []netip.AddrPort{netip.MustParseAddrPort("127.0.0.53:53")}
	for _, domain := range domains {
		state.Split = append(
			state.Split,
			dnsScope{Domains: []string{domain.Domain}, Servers: state.Default.Servers, IfIndex: 0, Order: 0},
		)
		if !domain.RouteOnly {
			state.Search = append(state.Search, domain.Domain)
		}
	}

	if err := source.resolvedDefault(ctx, connection, properties, &state); err != nil {
		return dnsSnapshot{}, err
	}

	return state, nil
}

func readLinuxResolvConf(path string) (dnsSnapshot, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return dnsSnapshot{}, fmt.Errorf("read resolv.conf: %w", err)
	}

	state := dnsSnapshot{}

	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		line, _, _ := strings.Cut(scanner.Text(), "#")
		line, _, _ = strings.Cut(line, ";")

		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}

		switch fields[0] {
		case "nameserver":
			if len(fields) < 2 {
				return dnsSnapshot{}, fmt.Errorf("nameserver has no address")
			}

			addr, err := netip.ParseAddr(fields[1])
			if err != nil {
				return dnsSnapshot{}, fmt.Errorf("parse nameserver: %w", err)
			}

			server := netip.AddrPortFrom(addr.Unmap(), 53)
			if !slices.Contains(state.Default.Servers, server) {
				state.Default.Servers = append(state.Default.Servers, server)
			}
		case "search", "domain":
			state.Search = slices.Clone(fields[1:])
		}
	}

	if err := scanner.Err(); err != nil {
		return dnsSnapshot{}, fmt.Errorf("scan resolv.conf: %w", err)
	}

	return state, nil
}

func (source linuxDNSSource) resolvedDefault(ctx context.Context, connection *dbus.Conn,
	properties map[string]dbus.Variant, state *dnsSnapshot,
) error {
	var servers []struct {
		Index   int32
		Family  int32
		Address []byte
	}

	value, found := properties["DNS"]
	if !found {
		return fmt.Errorf("resolved DNS property missing")
	}

	if err := value.Store(&servers); err != nil {
		return fmt.Errorf("decode resolved DNS: %w", err)
	}

	var routeIdentity []string

	for _, server := range servers {
		if server.Index != 0 {
			enabled, err := resolvedLinkDefault(ctx, connection, server.Index)
			if err != nil {
				return err
			}

			if !enabled {
				continue
			}
		}

		address, ok := netip.AddrFromSlice(server.Address)
		if !ok || (server.Family != 2 && server.Family != 10) ||
			(server.Family == 2 && !address.Is4()) || (server.Family == 10 && !address.Is6()) {
			return fmt.Errorf("invalid resolved DNS address")
		}

		if address.IsLinkLocalUnicast() && server.Index > 0 {
			address = address.WithZone(fmt.Sprint(server.Index))
		}

		iface, err := source.lookup(address)
		if err != nil {
			return fmt.Errorf("route to resolved upstream %s: %w", address, err)
		}

		state.VPNDefault = state.VPNDefault || linuxVPNInterface(iface)
		routeIdentity = append(
			routeIdentity,
			fmt.Sprintf("route:%s:%d:%s", address, iface.Attrs().Index, iface.Attrs().Name),
		)
	}

	state.SourceIdentity += "\n" + dnsSourceIdentity(routeIdentity)

	return nil
}

func resolvedLinkDefault(ctx context.Context, connection *dbus.Conn, index int32) (bool, error) {
	var path dbus.ObjectPath
	if err := connection.Object(resolvedService, resolvedPath).CallWithContext(ctx,
		resolvedManager+".GetLink", 0, index).Store(&path); err != nil {
		return false, fmt.Errorf("get resolved link: %w", err)
	}

	var value dbus.Variant
	if err := connection.Object(resolvedService, path).CallWithContext(ctx,
		"org.freedesktop.DBus.Properties.Get", 0, "org.freedesktop.resolve1.Link", "DefaultRoute").
		Store(&value); err != nil {
		return false, fmt.Errorf("read resolved default route: %w", err)
	}

	var enabled bool
	if err := value.Store(&enabled); err != nil {
		return false, fmt.Errorf("decode resolved default route: %w", err)
	}

	return enabled, nil
}

func linuxVPNInterface(link netlink.Link) bool {
	switch link.Type() {
	case "tun", "tuntap", "wireguard", "ppp", "ipip", "ip6tnl", "xfrm":
		return true
	default:
		return link.Attrs().EncapType == "none" || link.Attrs().EncapType == "ppp"
	}
}

func systemLinuxDNS() linuxDNSSource {
	return linuxDNSSource{
		published: nil,
		connect: func(ctx context.Context) (*dbus.Conn, error) {
			connection, err := dbus.ConnectSystemBus(
				dbus.WithContext(ctx),
				dbus.WithSignalHandler(dbus.NewSequentialSignalHandler()),
			)
			if err != nil {
				return nil, fmt.Errorf("connect system bus: %w", err)
			}

			return connection, nil
		},
		path: "/etc/resolv.conf", lookup: resolverInterface, routeSocket: openLinuxDNSRoutes, readRoute: unix.Read,
	}
}

func readSysDNS(ctx context.Context) (dnsSnapshot, error) { return systemLinuxDNS().read(ctx) }

func resolverInterface(address netip.Addr) (netlink.Link, error) {
	if zone := address.Zone(); zone != "" {
		iface, err := netlink.LinkByName(zone)
		if index, parseErr := strconv.Atoi(zone); parseErr == nil {
			iface, err = netlink.LinkByIndex(index)
		}

		if err != nil {
			return nil, fmt.Errorf("find DNS zone: %w", err)
		}

		return iface, nil
	}

	routes, err := netlink.RouteGet(net.IP(address.AsSlice()))
	if err != nil {
		return nil, fmt.Errorf("get DNS route: %w", err)
	}

	if len(routes) == 0 {
		return nil, fmt.Errorf("no route to DNS server %s", address)
	}

	iface, err := netlink.LinkByIndex(routes[0].LinkIndex)
	if err != nil {
		return nil, fmt.Errorf("find DNS interface: %w", err)
	}

	return iface, nil
}

func (source linuxDNSSource) watch(ctx context.Context, changed func()) error {
	if changed == nil {
		return errors.New("DNS change callback is nil")
	}

	if ctx.Err() != nil {
		return nil
	}

	connection, err := source.connect(ctx)
	if err != nil {
		return fmt.Errorf("watch DNS bus: %w", err)
	}

	defer func() { _ = connection.Close() }()

	signals := make(chan *dbus.Signal, 16)

	connection.Signal(signals)
	defer connection.RemoveSignal(signals)

	matches := [][]dbus.MatchOption{
		{
			dbus.WithMatchSender(resolvedService),
			dbus.WithMatchInterface("org.freedesktop.DBus.Properties"),
			dbus.WithMatchMember("PropertiesChanged"),
		},
		{
			dbus.WithMatchSender("org.freedesktop.DBus"),
			dbus.WithMatchInterface("org.freedesktop.DBus"),
			dbus.WithMatchMember("NameOwnerChanged"),
			dbus.WithMatchArg(0, resolvedService),
		},
	}
	for _, options := range matches {
		if err := connection.AddMatchSignalContext(ctx, options...); err != nil {
			return fmt.Errorf("subscribe to DNS changes: %w", err)
		}
	}

	routeFD, err := source.routeSocket()
	if err != nil {
		return err
	}

	defer func() { _ = unix.Close(routeFD) }()

	return source.watchChanges(ctx, connection, signals, routeFD, changed)
}

func (source linuxDNSSource) watchChanges(
	ctx context.Context,
	connection *dbus.Conn,
	signals <-chan *dbus.Signal,
	routeFD int,
	changed func(),
) error {
	previous := linuxDNSFileState(source.path)
	routeBuffer := make([]byte, 8192)

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	// resolved emits no Domains/DefaultRoute changes, and route-only updates leave the stub file unchanged.
	reconcile := time.NewTicker(time.Second)
	defer reconcile.Stop()

	if ctx.Err() != nil {
		return nil
	}

	changed()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-connection.Context().Done():
			return linuxDNSWatchEnded(ctx, "DNS bus disconnected")
		case signal, open := <-signals:
			if !open {
				return linuxDNSWatchEnded(ctx, "DNS bus signal channel closed")
			}

			// The bus also sends NameAcquired directly, independently of our match rules.
			if signal.Name != "org.freedesktop.DBus.Properties.PropertiesChanged" &&
				signal.Name != "org.freedesktop.DBus.NameOwnerChanged" {
				continue
			}

		case <-reconcile.C:
			snapshot, failure := source.watchSnapshot(ctx, connection)
			if source.matchesPublished(snapshot, failure) {
				continue
			}

		case <-ticker.C:
			current := linuxDNSFileState(source.path)

			updated, err := pollLinuxDNSRoutes(ctx, routeFD, routeBuffer, source.readRoute)
			if ctx.Err() != nil {
				return nil
			}

			if err != nil {
				return err
			}

			if current == previous && !updated {
				continue
			}

			previous = current
		}

		if ctx.Err() != nil {
			return nil
		}

		changed()
	}
}

func (source linuxDNSSource) matchesPublished(snapshot dnsSnapshot, failure string) bool {
	if source.published == nil {
		return false
	}

	published := source.published()
	if failure != "" {
		return published.ReadErr != nil
	}

	return reflect.DeepEqual(snapshot, published)
}

func linuxDNSWatchEnded(ctx context.Context, reason string) error {
	if ctx.Err() == nil {
		return errors.New(reason)
	}

	return nil
}

func (source linuxDNSSource) watchSnapshot(ctx context.Context, connection *dbus.Conn) (dnsSnapshot, string) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	state, err := source.readConnection(ctx, connection)
	if err != nil {
		return dnsSnapshot{}, err.Error()
	}

	return cloneDNSState(state), ""
}

func linuxDNSFileState(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return "error: " + err.Error()
	}

	return "data: " + string(data)
}

func watchSysDNS(ctx context.Context, changed func(), published func() dnsSnapshot) error {
	source := systemLinuxDNS()
	source.published = published

	return source.watch(ctx, changed)
}

func openLinuxDNSRoutes() (int, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, unix.NETLINK_ROUTE)
	if err != nil {
		return -1, fmt.Errorf("open DNS route notifications: %w", err)
	}

	address := &unix.SockaddrNetlink{
		Family: unix.AF_NETLINK,
		Groups: unix.RTMGRP_LINK | unix.RTMGRP_IPV4_ROUTE | unix.RTMGRP_IPV6_ROUTE |
			unix.RTMGRP_IPV4_IFADDR | unix.RTMGRP_IPV6_IFADDR |
			(1 << (unix.RTNLGRP_IPV4_RULE - 1)) | (1 << (unix.RTNLGRP_IPV6_RULE - 1)),
		Pid: 0,
		Pad: 0,
	}
	if err := unix.Bind(fd, address); err != nil {
		_ = unix.Close(fd)
		return -1, fmt.Errorf("subscribe to DNS route changes: %w", err)
	}

	return fd, nil
}

func pollLinuxDNSRoutes(ctx context.Context, fd int, buffer []byte, read func(int, []byte) (int, error)) (bool, error) {
	updated := false

	// Yield so refresh and cancellation progress even when the route socket stays readable.
	for range 64 {
		if err := ctx.Err(); err != nil {
			return false, fmt.Errorf("poll DNS route changes: %w", err)
		}

		_, err := read(fd, buffer)
		if errors.Is(err, unix.EINTR) {
			continue
		}

		if errors.Is(err, unix.EAGAIN) {
			return updated, nil
		}

		if errors.Is(err, unix.ENOBUFS) {
			updated = true
			continue
		}

		if err != nil {
			return false, fmt.Errorf("read DNS route notification: %w", err)
		}

		updated = true
	}

	return updated, nil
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

		iface, err := net.InterfaceByIndex(index)
		if err != nil {
			return fmt.Errorf("find DNS bind interface: %w", err)
		}

		var bindErr error

		if err := raw.Control(func(fd uintptr) { bindErr = unix.BindToDevice(int(fd), iface.Name) }); err != nil {
			return fmt.Errorf("control DNS socket: %w", err)
		}

		if bindErr != nil {
			return fmt.Errorf("bind DNS interface %d: %w", index, bindErr)
		}

		return nil
	}
}

func readHostDNS(ctx context.Context) (dnsScope, error) {
	if err := ctx.Err(); err != nil {
		return dnsScope{}, fmt.Errorf("read current host DNS: %w", err)
	}

	state, err := readLinuxResolvConf("/etc/resolv.conf")

	return state.Default, err
}

func resolvedSourceIdentity(properties map[string]dbus.Variant) (string, error) {
	var (
		servers []struct {
			Index   int32
			Family  int32
			Address []byte
		}
		extended []struct {
			Index   int32
			Family  int32
			Address []byte
			Port    uint16
			Name    string
		}
		domains []struct {
			Index     int32
			Domain    string
			RouteOnly bool
		}
	)

	fields := []struct {
		name   string
		target any
	}{
		{"DNS", &servers}, {"DNSEx", &extended}, {"Domains", &domains},
	}
	for _, field := range fields {
		value, ok := properties[field.name]
		if !ok {
			continue
		}

		if err := value.Store(field.target); err != nil {
			return "", fmt.Errorf("decode resolved %s identity: %w", field.name, err)
		}
	}

	var entries []string
	for _, server := range servers {
		entries = append(entries, fmt.Sprintf("dns:%d:%d:%x", server.Index, server.Family, server.Address))
	}

	for _, server := range extended {
		entries = append(
			entries,
			fmt.Sprintf("dnsex:%d:%d:%x:%d:%q", server.Index, server.Family, server.Address, server.Port, server.Name),
		)
	}

	for _, domain := range domains {
		entries = append(entries, fmt.Sprintf("domain:%d:%q:%t", domain.Index, domain.Domain, domain.RouteOnly))
	}

	return dnsSourceIdentity(entries), nil
}
