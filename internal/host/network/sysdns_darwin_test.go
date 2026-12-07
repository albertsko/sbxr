package network

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/vm"
	"github.com/ebitengine/purego"
	"github.com/miekg/dns"
	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

const (
	darwinDomain      = "corp.example"
	darwinAuto        = "auto"
	darwinFirstDomain = "first.test"
)

func nativeDictionary(t *testing.T, api *nativeAPI, xml string) uintptr {
	t.Helper()

	var (
		createData func(uintptr, *byte, int64) uintptr
		parse      func(uintptr, uintptr, uint64, uintptr) uintptr
	)

	purego.RegisterLibFunc(&createData, api.coreFoundation, "CFDataCreate")
	purego.RegisterLibFunc(&parse, api.coreFoundation, "CFPropertyListCreateFromXMLData")

	data := []byte(`<?xml version="1.0"?><plist version="1.0"><dict>` + xml + `</dict></plist>`)

	ref := createData(0, &data[0], int64(len(data)))
	defer api.cfRelease(ref)

	dict := parse(0, ref, 0, 0)
	if dict == 0 {
		t.Fatal("invalid fixture plist")
	}

	t.Cleanup(func() { api.cfRelease(dict) })

	return dict
}

func TestDarwinScopedDNS(t *testing.T) {
	t.Parallel()

	api, err := openNativeAPI()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := api.close(); err != nil {
			t.Error(err)
		}
	})
	dict := nativeDictionary(t, api, `
 
<key>ServerAddresses</key><array><string>10.9.0.1</string></array>
 
<key>SupplementalMatchDomains</key><array><string>corp.example</string></array>
 
<key>SupplementalMatchOrders</key><array><integer>50</integer></array>
 
<key>InterfaceIndex</key><integer>7</integer>`)

	scopes, err := api.scopesFromDictionary(dict)
	if err != nil {
		t.Fatal(err)
	}

	state := dnsSnapshot{Split: scopes}

	got := chooseRoute(vm.DNS{Mode: darwinAuto}, state, "db.corp.example")
	if got.Public ||
		got.Host.IfIndex != 7 {
		t.Fatalf("scoped route = %+v, want host interface 7", got)
	}

	if !chooseRoute(vm.DNS{Mode: darwinAuto}, state, "outside.example").Public {
		t.Fatal("outside name must use public DNS")
	}
}

func TestDarwinSearchIsNotSupplemental(t *testing.T) {
	t.Parallel()

	api, err := openNativeAPI()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := api.close(); err != nil {
			t.Error(err)
		}
	})
	dict := nativeDictionary(
		t,
		api,
		`
<key>ServerAddresses</key><array><string>10.9.0.1</string></array>
<key>SearchDomains</key><array><string>corp.example</string></array>`,
	)

	scopes, err := api.scopesFromDictionary(dict)
	if err != nil {
		t.Fatal(err)
	}

	if len(scopes) != 0 {
		t.Fatalf("search-only dictionary created supplemental scopes: %+v", scopes)
	}
}

func TestDarwinResolverFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := os.WriteFile(
		filepath.Join(dir, darwinDomain),
		[]byte("nameserver 10.1.2.3\nnameserver fe80::1%lo0\nport 5353\nsearch_order 42\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(
		filepath.Join(dir, "ignored.example"),
		[]byte("domain override.example\nnameserver 10.2.3.4\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	scopes, err := readResolverFiles(dir)
	if err != nil {
		t.Fatal(err)
	}

	if len(scopes) != 2 ||
		!reflect.DeepEqual(scopes[0].Domains, []string{darwinDomain}) ||
		scopes[0].Order != 42 ||
		!reflect.DeepEqual(
			scopes[0].Servers,
			[]netip.AddrPort{
				netip.MustParseAddrPort("10.1.2.3:5353"),
				netip.MustParseAddrPort("[fe80::1%lo0]:5353"),
			},
		) ||
		scopes[1].Domains[0] != "override.example" {
		t.Fatalf("resolver files = %+v", scopes)
	}

	missing, err := readResolverFiles(filepath.Join(dir, "missing"))
	if err != nil ||
		len(missing) != 0 {
		t.Fatalf("missing optional directory = %v, %v", missing, err)
	}

	if _, err := readResolverFiles(filepath.Join(dir, darwinDomain)); err == nil {
		t.Fatal("non-directory source succeeded")
	}

	if err := os.WriteFile(filepath.Join(dir, "bad"), []byte("nameserver invalid\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := readResolverFiles(dir); err == nil {
		t.Fatal("invalid resolver source succeeded")
	}
}

func TestDarwinDictionarySnapshot(t *testing.T) {
	t.Parallel()

	api, err := openNativeAPI()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := api.close(); err != nil {
			t.Error(err)
		}
	})
	global := nativeDictionary(
		t,
		api,
		`
<key>ServerAddresses</key><array><string>192.0.2.1</string><string>192.0.2.2</string></array>
<key>SearchDomains</key><array><string>global.example</string></array>`,
	)
	service := nativeDictionary(
		t,
		api,
		`
<key>ServerAddresses</key><array><string>fe80::1%lo0</string></array>
<key>SearchDomains</key><array><string>search.example</string></array>
<key>SupplementalMatchDomains</key><array><string></string><string>corp.example</string></array>
<key>SupplementalMatchOrders</key><array><integer>200</integer><integer>50</integer></array>
<key>InterfaceIndex</key><integer>7</integer>`,
	)

	state := dnsSnapshot{}
	if err := api.addDictionary(&state, global, true); err != nil {
		t.Fatal(err)
	}

	if err := api.addDictionary(&state, service, false); err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(state.Search, []string{"global.example", "search.example"}) {
		t.Fatalf("search domains = %v", state.Search)
	}

	if !reflect.DeepEqual(
		state.Default.Servers,
		[]netip.AddrPort{
			netip.MustParseAddrPort("192.0.2.1:53"),
			netip.MustParseAddrPort("192.0.2.2:53"),
		},
	) {
		t.Fatalf("defaults = %v", state.Default)
	}

	if len(state.Split) != 2 ||
		state.Split[0].Domains[0] != "" ||
		state.Split[0].Order != 200 ||
		state.Split[1].Order != 50 {
		t.Fatalf("supplemental scopes = %+v", state.Split)
	}

	if got := chooseRoute(vm.DNS{Mode: darwinAuto}, state, "outside.example"); got.Public ||
		got.Host.IfIndex != 7 {
		t.Fatalf("catch-all route = %+v", got)
	}
}

func TestDarwinResolverInterface(t *testing.T) {
	t.Parallel()

	loopback, err := net.InterfaceByName("lo0")
	if err != nil {
		t.Fatal(err)
	}

	for _, address := range []string{"127.0.0.1", "::1", "fe80::1%lo0", "fe80::1%" + strconv.Itoa(loopback.Index)} {
		got, err := resolverInterface(t.Context(), netip.MustParseAddr(address))
		if err != nil {
			t.Fatal(err)
		}

		if got.Index != loopback.Index {
			t.Fatalf("route to %s uses %+v, want lo0", address, got)
		}
	}
}

func TestDarwinBoundSockets(t *testing.T) {
	t.Parallel()

	loopback, err := net.InterfaceByName("lo0")
	if err != nil {
		t.Fatal(err)
	}

	for _, network := range []string{"udp4", "tcp4", "udp6", "tcp6"} {
		t.Run(network, func(t *testing.T) {
			t.Parallel()

			address := "127.0.0.1:0"
			level, option := unix.IPPROTO_IP, unix.IP_BOUND_IF

			if strings.HasSuffix(network, "6") {
				address = "[::1]:0"
				level, option = unix.IPPROTO_IPV6, unix.IPV6_BOUND_IF
			}

			var endpoint string

			if strings.HasPrefix(network, "udp") {
				listener, err := (&net.ListenConfig{}).ListenPacket(t.Context(), network, address)
				if err != nil {
					t.Fatal(err)
				}
				defer listener.Close()

				endpoint = listener.LocalAddr().String()
			} else {
				listener, err := (&net.ListenConfig{}).Listen(t.Context(), network, address)
				if err != nil {
					t.Fatal(err)
				}
				defer listener.Close()

				endpoint = listener.Addr().String()
			}

			dialer := new(net.Dialer)
			bindDNSInterface(dialer, loopback.Index)

			conn, err := dialer.DialContext(t.Context(), network, endpoint)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			raw, err := conn.(syscall.Conn).SyscallConn()
			if err != nil {
				t.Fatal(err)
			}

			var (
				index   int
				sockErr error
			)

			if err := raw.Control(
				func(fd uintptr) { index, sockErr = unix.GetsockoptInt(int(fd), level, option) },
			); err != nil {
				t.Fatal(err)
			}

			if sockErr != nil {
				t.Fatal(sockErr)
			}

			if index != loopback.Index {
				t.Fatalf("bound index = %d, want %d", index, loopback.Index)
			}
		})
	}
}

func TestDarwinDomainlessVPN(t *testing.T) {
	t.Parallel()

	state := dnsSnapshot{
		Default: dnsScope{
			Servers: []netip.AddrPort{
				netip.MustParseAddrPort("10.9.0.1:53"),
				netip.MustParseAddrPort("10.9.0.2:53"),
			},
		},
	}

	err := completeDNSRoutes(&state, func(address netip.Addr) (*net.Interface, error) {
		if address.String() != "10.9.0.1" {
			t.Fatalf("route lookup = %s, want actual first default DNS server", address)
		}

		return &net.Interface{Index: 7, Name: "utun7"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	got := chooseRoute(vm.DNS{Mode: darwinAuto}, state, "outside.example")
	if got.Public ||
		got.Host.IfIndex != 7 ||
		!state.VPNDefault {
		t.Fatalf("domainless VPN route = %+v, snapshot %+v", got, state)
	}
}

func TestReadMatchesScutilDefaultResolver(t *testing.T) {
	t.Parallel()

	config, err := readSysDNS(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	command := exec.CommandContext(t.Context(), "/usr/sbin/scutil", "--dns")

	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("scutil --dns: %v\n%s", err, output)
	}

	want, err := scutilDefaultServers(output)
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(config.Default.Servers, want) {
		t.Errorf("SCDynamicStore default servers = %v, scutil defaults = %v", config.Default.Servers, want)
	}
}

func scutilDefaultServers(output []byte) ([]netip.AddrPort, error) {
	type resolver struct {
		domain  bool
		port    uint16
		servers []netip.Addr
	}

	var (
		resolvers []resolver
		current   *resolver
	)

	scanner := bufio.NewScanner(bytes.NewReader(output))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "DNS configuration (for scoped queries)" {
			break
		}

		if strings.HasPrefix(line, "resolver #") {
			resolvers = append(resolvers, resolver{port: dnsPort})
			current = &resolvers[len(resolvers)-1]

			continue
		}

		if current == nil {
			continue
		}

		if strings.HasPrefix(line, "domain") && !strings.HasPrefix(line, "search domain") {
			current.domain = true
			continue
		}

		if strings.HasPrefix(line, "port") {
			value, ok := scutilValue(line)
			if !ok {
				return nil, fmt.Errorf("parse scutil port line %q", line)
			}

			port, err := strconv.ParseUint(value, 10, 16)
			if err != nil {
				return nil, fmt.Errorf("parse scutil DNS port %q: %w", value, err)
			}

			current.port = uint16(port)

			continue
		}

		if !strings.HasPrefix(line, "nameserver[") {
			continue
		}

		value, ok := scutilValue(line)
		if !ok {
			return nil, fmt.Errorf("parse scutil nameserver line %q", line)
		}

		addr, err := netip.ParseAddr(value)
		if err != nil {
			return nil, fmt.Errorf("parse scutil nameserver %q: %w", value, err)
		}

		current.servers = append(current.servers, addr)
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan scutil output: %w", err)
	}

	for _, resolver := range resolvers {
		if resolver.domain ||
			len(resolver.servers) == 0 {
			continue
		}

		servers := make([]netip.AddrPort, 0, len(resolver.servers))
		for _, addr := range resolver.servers {
			servers = append(servers, netip.AddrPortFrom(addr.Unmap(), resolver.port))
		}

		return servers, nil
	}

	return nil, fmt.Errorf("scutil output has no default resolver:\n%s", output)
}

func scutilValue(line string) (string, bool) {
	_, value, ok := strings.Cut(line, ":")
	return strings.TrimSpace(value), ok
}

func TestDarwinWatch(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	dir := filepath.Join(t.TempDir(), "resolver")

	changes := make(chan string, 32)

	done := make(chan error, 1)
	go func() {
		done <- watchSysDNSDirectory(ctx, dir, func() {
			value := "empty"
			if _, err := os.Stat(dir); os.IsNotExist(err) {
				value = "missing"
			}

			scopes, err := readResolverFiles(dir)
			if err != nil {
				value = err.Error()
			}

			if len(scopes) > 0 && len(scopes[0].Servers) > 0 {
				value = scopes[0].Servers[0].String()
			}

			select {
			case changes <- value:
			case <-ctx.Done():
			}
		})
	}()

	waitChange := func(want string) {
		t.Helper()

		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()

		for {
			select {
			case got := <-changes:
				if got == want {
					return
				}
			case err := <-done:
				t.Fatalf("watch stopped: %v", err)
			case <-timer.C:
				t.Fatalf("missing DNS change notification for %s", want)
			}
		}
	}
	waitChange("missing")

	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	waitChange("empty")

	file := filepath.Join(dir, darwinDomain)
	if err := os.WriteFile(file, []byte("nameserver 127.0.0.1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	waitChange("127.0.0.1:53")

	if err := os.WriteFile(file, []byte("nameserver 127.0.0.2\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	waitChange("127.0.0.2:53")

	replacement := filepath.Join(t.TempDir(), "replacement")
	if err := os.WriteFile(replacement, []byte("nameserver 127.0.0.3\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Rename(replacement, file); err != nil {
		t.Fatal(err)
	}

	waitChange("127.0.0.3:53")

	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}

	waitChange("empty")
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("watch did not join on cancel")
	}
}

func TestDarwinRouteNotifications(t *testing.T) {
	t.Parallel()

	for _, kind := range []int{unix.RTM_ADD, unix.RTM_DELETE, unix.RTM_CHANGE, unix.RTM_GET} {
		message := &route.RouteMessage{
			Version: unix.RTM_VERSION,
			Type:    kind,
			ID:      uintptr(os.Getpid()),
			Seq:     1,
			Addrs:   []route.Addr{&route.Inet4Addr{IP: [4]byte{10, 9, 0, 1}}},
		}

		wire, err := message.Marshal()
		if err != nil {
			t.Fatal(err)
		}

		changed, err := dnsRouteChanged(wire)
		if err != nil {
			t.Fatal(err)
		}

		if changed != (kind != unix.RTM_GET) {
			t.Fatalf("route message %d: changed=%v", kind, changed)
		}
	}
}

func TestDarwinNativeWatchCancel(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- watchSysDNS(ctx, cancel, nil) }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("native watcher did not subscribe and cancel")
	}
}

func TestDarwinNamedInterface(t *testing.T) {
	t.Parallel()

	api, err := openNativeAPI()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := api.close(); err != nil {
			t.Error(err)
		}
	})
	dict := nativeDictionary(t, api, `
<key>ServerAddresses</key><array><string>127.0.0.1</string></array>
<key>SupplementalMatchDomains</key><array><string>corp.example</string></array>
<key>InterfaceName</key><string>lo0</string>`)

	scopes, err := api.scopesFromDictionary(dict)
	if err != nil {
		t.Fatal(err)
	}

	iface, err := net.InterfaceByName("lo0")
	if err != nil {
		t.Fatal(err)
	}

	if len(scopes) != 1 ||
		scopes[0].IfIndex != iface.Index {
		t.Fatalf("named interface scope = %+v", scopes)
	}
}

func TestDarwinUnavailableStore(t *testing.T) {
	t.Parallel()

	api, err := openNativeAPI()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := api.close(); err != nil {
			t.Error(err)
		}
	})
	// A broken configd connection cannot be induced without disrupting the host.
	api.scDynamicStoreCopyValue = func(uintptr, uintptr) uintptr { return 0 }
	api.scDynamicStoreCopyKeyList = func(uintptr, uintptr) uintptr { return 0 }

	api.scError = func() int32 { return 2002 }
	if _, _, err := api.copyDictionary(0, globalDNSKey); err == nil {
		t.Fatal("unavailable native store returned successful empty DNS")
	}

	if err := api.readServices(0, new(dnsSnapshot)); err == nil {
		t.Fatal("unavailable service list returned successful empty DNS")
	}

	api.scError = func() int32 { return 1004 }
	if _, found, err := api.copyDictionary(0, globalDNSKey); err != nil ||
		found {
		t.Fatalf("missing optional key: found=%v err=%v", found, err)
	}
}

func TestMakeScopesUsesPerDomainSupplementalOrder(t *testing.T) {
	t.Parallel()

	server := netip.MustParseAddrPort("192.0.2.1:53")

	scopes, err := makeScopes(
		[]string{darwinFirstDomain, "SECOND.TEST."},
		[]int32{200, 100},
		300,
		[]netip.AddrPort{server},
	)
	if err != nil {
		t.Fatal(err)
	}

	want := []dnsScope{
		{
			Domains: []string{darwinFirstDomain},
			Servers: []netip.AddrPort{server},
			Order:   200,
		},
		{
			Domains: []string{"second.test"},
			Servers: []netip.AddrPort{server},
			Order:   100,
		},
	}
	if !slices.EqualFunc(scopes, want, func(left, right dnsScope) bool {
		return slices.Equal(left.Domains, right.Domains) &&
			slices.Equal(left.Servers, right.Servers) &&
			left.Order == right.Order
	}) {
		t.Errorf("makeScopes() = %+v, want %+v", scopes, want)
	}
}

func TestMakeScopesRejectsInvalidSupplementalOrders(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		orders []int32
	}{
		{name: "length mismatch", orders: []int32{100}},
		{name: "negative order", orders: []int32{100, -1}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := makeScopes(
				[]string{darwinFirstDomain, "second.test"},
				test.orders,
				300,
				nil,
			)
			if err == nil {
				t.Fatal("makeScopes() succeeded, want an error")
			}
		})
	}
}

func TestDarwinBoundDNSFallback(t *testing.T) {
	t.Parallel()
	endpoint := hostDNSFixture(t, func(w dns.ResponseWriter, q *dns.Msg) {
		answer := new(dns.Msg)
		answer.SetReply(q)

		answer.Truncated = strings.HasPrefix(w.LocalAddr().Network(), "udp")
		if err := w.WriteMsg(answer); err != nil {
			t.Error(err)
		}
	})

	iface, err := net.InterfaceByName("lo0")
	if err != nil {
		t.Fatal(err)
	}

	dialer := new(net.Dialer)
	bindDNSInterface(dialer, iface.Index)
	control := dialer.Control

	var networks []string

	dialer.Control = func(network, address string, raw syscall.RawConn) error {
		if err := control(network, address, raw); err != nil {
			return err
		}

		var (
			index   int
			sockErr error
		)

		if err := raw.Control(
			func(fd uintptr) { index, sockErr = unix.GetsockoptInt(int(fd), unix.IPPROTO_IP, unix.IP_BOUND_IF) },
		); err != nil {
			return fmt.Errorf("control bound socket: %w", err)
		}

		if sockErr != nil {
			return fmt.Errorf("inspect bound socket: %w", sockErr)
		}

		if index != iface.Index {
			return fmt.Errorf("DNS socket bound to %d, want %d", index, iface.Index)
		}

		networks = append(networks, network)

		return nil
	}
	client := &dns.Client{Net: "udp", Dialer: dialer}
	query := new(dns.Msg)
	query.SetQuestion("db.corp.example.", dns.TypeA)

	answer, _, err := client.ExchangeContext(t.Context(), query, endpoint.String())
	if err != nil {
		t.Fatal(err)
	}

	if !answer.Truncated {
		t.Fatal("UDP fixture was not truncated")
	}

	client.Net = tcpNetwork

	answer, _, err = client.ExchangeContext(t.Context(), query, endpoint.String())
	if err != nil {
		t.Fatal(err)
	}

	if answer.Truncated || !slices.Equal(networks, []string{"udp4", "tcp4"}) {
		t.Fatalf("fallback sockets = %v, answer = %v", networks, answer)
	}
}
