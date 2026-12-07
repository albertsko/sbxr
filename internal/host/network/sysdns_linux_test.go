package network

import (
	"bufio"
	"context"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/vm"
	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

const (
	resolvedGetAllMethod    = "GetAll"
	linuxTestDomain         = "corp.example"
	linuxTestAuto           = "auto"
	resolvedDomainsProperty = "Domains"
	resolvedDNSProperty     = "DNS"
)

type resolvedDomain struct {
	Index     int32
	Domain    string
	RouteOnly bool
}

type resolvedDNS struct {
	Index   int32
	Family  int32
	Address []byte
}

func TestResolvedDomainDiscovery(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		domain      string
		routeOnly   bool
		outsideHost bool
		search      bool
	}{
		{"routing", linuxTestDomain, true, false, false},
		{"search", linuxTestDomain, false, false, true},
		{"root", ".", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source, server := resolvedFixture(t)

			_, err := prop.Export(server, resolvedPath, prop.Map{
				resolvedManager: {
					resolvedDomainsProperty: {Value: []resolvedDomain{{2, tc.domain, tc.routeOnly}}},
					resolvedDNSProperty:     {Value: []resolvedDNS{{0, 2, []byte{127, 0, 0, 1}}}},
				},
			})
			if err != nil {
				t.Fatal(err)
			}

			state, err := source.read(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			route := chooseRoute(vm.DNS{Mode: linuxTestAuto}, state, "db.corp.example")
			if route.Public {
				t.Fatal("db.corp.example uses public DNS, want resolved stub")
			}

			if len(route.Host.Servers) == 0 || route.Host.Servers[0].String() != "127.0.0.53:53" {
				t.Fatalf("host servers = %v, want 127.0.0.53:53", route.Host.Servers)
			}

			if got := chooseRoute(vm.DNS{Mode: linuxTestAuto}, state, "outside.example"); got.Public == tc.outsideHost {
				t.Fatalf("outside public = %v, want %v", got.Public, !tc.outsideHost)
			}

			if got := strings.Join(state.Search, ","); (got == linuxTestDomain) != tc.search {
				t.Fatalf("search = %q", got)
			}
		})
	}
}

func resolvedFixture(t *testing.T, options ...dbus.ConnOption) (linuxDNSSource, *dbus.Conn) {
	t.Helper()
	command := exec.CommandContext(
		t.Context(),
		"dbus-daemon",
		"--session",
		"--nofork",
		"--nopidfile",
		"--print-address=1",
	)

	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := command.Start(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = command.Process.Kill(); _ = command.Wait() })

	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}

	address := strings.TrimSpace(line)

	server, err := dbus.Connect(address)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = server.Close() })

	if _, err := server.RequestName(resolvedService, dbus.NameFlagDoNotQueue); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(path, []byte("nameserver 127.0.0.1\nsearch fallback.example\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	pair := linuxDNSQuietSocket(t)

	return linuxDNSSource{
		routeSocket: func() (int, error) { return unix.Dup(pair[0]) },
		readRoute:   unix.Read,
		connect: func(ctx context.Context) (*dbus.Conn, error) {
			return dbus.Connect(address, append([]dbus.ConnOption{dbus.WithContext(ctx)}, options...)...)
		},
		path: path,
		lookup: func(_ netip.Addr) (netlink.Link, error) {
			return &netlink.Device{Index: 1, Name: "lo"}, nil
		},
	}, server
}

func TestLinuxDNSAbsentAndUnavailable(t *testing.T) {
	t.Parallel()
	t.Run("absent", func(t *testing.T) {
		t.Parallel()

		source, server := resolvedFixture(t)
		if _, err := server.ReleaseName(resolvedService); err != nil {
			t.Fatal(err)
		}

		state, err := source.read(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		if len(state.Default.Servers) != 1 || state.Default.Servers[0].String() != "127.0.0.1:53" {
			t.Fatalf("fallback servers = %v", state.Default.Servers)
		}

		if strings.Join(state.Search, ",") != "fallback.example" {
			t.Fatalf("search = %v", state.Search)
		}

		if chooseRoute(vm.DNS{Mode: linuxTestAuto}, state, "db.fallback.example").Public {
			t.Fatal("fallback search domain went public")
		}

		if !chooseRoute(vm.DNS{Mode: linuxTestAuto}, state, "outside.example").Public {
			t.Fatal("absent service forced host DNS")
		}
	})
	t.Run("unknown bus status", func(t *testing.T) {
		t.Parallel()
		source, _ := resolvedFixture(t)

		source.connect = func(ctx context.Context) (*dbus.Conn, error) {
			return dbus.Connect("unix:path="+filepath.Join(t.TempDir(), "missing"), dbus.WithContext(ctx))
		}
		if _, err := source.read(t.Context()); err == nil {
			t.Fatal("unknown service status used file fallback")
		}
	})
	t.Run("permission", func(t *testing.T) {
		t.Parallel()

		source, server := resolvedFixture(t)
		if err := server.ExportMethodTable(map[string]any{
			resolvedGetAllMethod: func(_ string) (map[string]dbus.Variant, *dbus.Error) {
				return nil, dbus.NewError("org.freedesktop.DBus.Error.AccessDenied", []any{"denied"})
			},
		}, resolvedPath, "org.freedesktop.DBus.Properties"); err != nil {
			t.Fatal(err)
		}

		if _, err := source.read(t.Context()); err == nil {
			t.Fatal("permission failure used file fallback")
		}
	})
	t.Run("empty", func(t *testing.T) {
		t.Parallel()
		source, server := resolvedFixture(t)

		_, err := prop.Export(server, resolvedPath, prop.Map{resolvedManager: {
			resolvedDomainsProperty: {Value: []resolvedDomain{}}, resolvedDNSProperty: {Value: []resolvedDNS{}},
		}})
		if err != nil {
			t.Fatal(err)
		}

		state, err := source.read(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		if !chooseRoute(vm.DNS{Mode: linuxTestAuto}, state, "outside.example").Public {
			t.Fatal("empty snapshot forced host DNS")
		}
	})
}

func TestLinuxResolvConf(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, text, servers, search string
		bad                         bool
	}{
		{"addresses", `# generated
nameserver 192.0.2.1
nameserver 2001:db8::53
nameserver 192.0.2.1 # duplicate
search first.example second.example # comment
options edns0
`, "192.0.2.1:53,[2001:db8::53]:53", "first.example,second.example", false},
		{"last search wins", "domain first.example\nsearch second.example\n", "", "second.example", false},
		{"invalid", "nameserver invalid\n", "", "", true},
		{"missing address", "nameserver\n", "", "", true},
		{"empty", "# no resolvers\n", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			source, server := resolvedFixture(t)
			if _, err := server.ReleaseName(resolvedService); err != nil {
				t.Fatal(err)
			}

			if err := os.WriteFile(source.path, []byte(tc.text), 0o600); err != nil {
				t.Fatal(err)
			}

			state, err := source.read(t.Context())
			if tc.bad {
				if err == nil {
					t.Fatal("invalid resolver accepted")
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			var servers []string
			for _, server := range state.Default.Servers {
				servers = append(servers, server.String())
			}

			if strings.Join(servers, ",") != tc.servers || strings.Join(state.Search, ",") != tc.search {
				t.Fatalf("snapshot = %+v", state)
			}
		})
	}
}

func TestLinuxDNSDefaultRoute(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name                            string
		resolved, defaultRoute, wantVPN bool
	}{
		{"resolved default tun", true, true, true},
		{"resolved split only tun", true, false, false},
		{"fallback tun", false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source, server := resolvedFixture(t)
			source.lookup = func(address netip.Addr) (netlink.Link, error) {
				if address.String() != "192.0.2.53" {
					t.Errorf("route lookup = %s, want upstream 192.0.2.53", address)
				}

				return &netlink.Tuntap{Index: 7, Name: "tun0"}, nil
			}

			if !tc.resolved {
				if _, err := server.ReleaseName(resolvedService); err != nil {
					t.Fatal(err)
				}

				if err := os.WriteFile(source.path, []byte("nameserver 192.0.2.53\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				link := dbus.ObjectPath("/org/freedesktop/resolve1/link/_7")

				if err := server.ExportMethodTable(
					map[string]any{"GetLink": func(index int32) (dbus.ObjectPath, *dbus.Error) {
						if index != 7 {
							return "", dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", nil)
						}

						return link, nil
					}},
					resolvedPath,
					resolvedManager,
				); err != nil {
					t.Fatal(err)
				}

				if _, err := prop.Export(
					server,
					link,
					prop.Map{"org.freedesktop.resolve1.Link": {"DefaultRoute": {Value: tc.defaultRoute}}},
				); err != nil {
					t.Fatal(err)
				}

				if _, err := prop.Export(server, resolvedPath, prop.Map{resolvedManager: {
					resolvedDomainsProperty: {
						Value: []resolvedDomain{},
					},
					resolvedDNSProperty: {Value: []resolvedDNS{{7, 2, []byte{192, 0, 2, 53}}}},
				}}); err != nil {
					t.Fatal(err)
				}
			}

			state, err := source.read(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if state.VPNDefault != tc.wantVPN {
				t.Fatalf("VPNDefault = %v, want %v", state.VPNDefault, tc.wantVPN)
			}

			if chooseRoute(vm.DNS{Mode: linuxTestAuto}, state, "outside.example").Public == tc.wantVPN {
				t.Fatal("incorrect outside route")
			}

			if tc.resolved && state.Default.IfIndex != 0 {
				t.Fatal("stub is bound to upstream interface")
			}
		})
	}
}

func TestLinuxDNSWatch(t *testing.T) {
	t.Parallel()
	source, server := resolvedFixture(t)

	properties, err := prop.Export(server, resolvedPath, prop.Map{resolvedManager: {
		resolvedDomainsProperty: {
			Value:    []resolvedDomain{},
			Emit:     prop.EmitTrue,
			Writable: true,
		},
		resolvedDNSProperty: {Value: []resolvedDNS{}},
	}})
	if err != nil {
		t.Fatal(err)
	}

	changed, done, cancel := startLinuxDNSWatch(t, source)
	awaitLinuxDNSChange(t, changed, done)

	if err := properties.Set(
		resolvedManager,
		resolvedDomainsProperty,
		dbus.MakeVariant([]resolvedDomain{{2, linuxTestDomain, true}}),
	); err != nil {
		t.Fatal(err)
	}

	awaitLinuxDNSChange(t, changed, done)

	state, err := source.read(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if chooseRoute(vm.DNS{Mode: linuxTestAuto}, state, "db.corp.example").Public {
		t.Fatal("property update missed")
	}

	if _, err := server.ReleaseName(resolvedService); err != nil {
		t.Fatal(err)
	}

	awaitLinuxDNSChange(t, changed, done)

	state, err = source.read(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if state.Default.Servers[0].String() != "127.0.0.1:53" {
		t.Fatalf("disappearance did not select files: %+v", state)
	}

	if _, err := server.RequestName(resolvedService, dbus.NameFlagDoNotQueue); err != nil {
		t.Fatal(err)
	}

	awaitLinuxDNSChange(t, changed, done)

	state, err = source.read(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if chooseRoute(vm.DNS{Mode: linuxTestAuto}, state, "db.corp.example").Public {
		t.Fatal("reappearance did not recover")
	}

	cancel()

	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestLinuxDNSWatchFiles(t *testing.T) {
	t.Parallel()

	source, server := resolvedFixture(t)
	if _, err := server.ReleaseName(resolvedService); err != nil {
		t.Fatal(err)
	}

	target := source.path + ".target"
	if err := os.Rename(source.path, target); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(target, source.path); err != nil {
		t.Fatal(err)
	}

	changed, done, cancel := startLinuxDNSWatch(t, source)
	awaitLinuxDNSChange(t, changed, done)

	replacement := target + ".new"
	if err := os.WriteFile(replacement, []byte("nameserver 127.0.0.2\nsearch new.example\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Rename(replacement, target); err != nil {
		t.Fatal(err)
	}

	awaitLinuxDNSChange(t, changed, done)

	state, err := source.read(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if state.Default.Servers[0].String() != "127.0.0.2:53" {
		t.Fatalf("target replacement missed: %+v", state)
	}

	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}

	awaitLinuxDNSChange(t, changed, done)

	if _, err := source.read(t.Context()); err == nil {
		t.Fatal("missing file read succeeded")
	}

	if err := os.WriteFile(replacement, []byte("nameserver ::1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(source.path); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(replacement, source.path); err != nil {
		t.Fatal(err)
	}

	awaitLinuxDNSChange(t, changed, done)

	state, err = source.read(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if state.Default.Servers[0].String() != "[::1]:53" {
		t.Fatalf("symlink replacement missed: %+v", state)
	}

	cancel()

	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func startLinuxDNSWatch(t *testing.T, source linuxDNSSource) (<-chan struct{}, <-chan error, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)

	changed := make(chan struct{}, 16)

	done := make(chan error, 1)
	go func() { done <- source.watch(ctx, func() { changed <- struct{}{} }) }()

	return changed, done, cancel
}

func awaitLinuxDNSChange(t *testing.T, changed <-chan struct{}, done <-chan error) {
	t.Helper()

	select {
	case <-changed:
	case err := <-done:
		t.Fatalf("watch stopped: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("no DNS change notification")
	}
}

func TestLinuxDNSWatchDisconnect(t *testing.T) {
	t.Parallel()
	source, _ := resolvedFixture(t)
	connect := source.connect
	clients := make(chan *dbus.Conn, 1)
	source.connect = func(ctx context.Context) (*dbus.Conn, error) {
		connection, err := connect(ctx)
		if err == nil {
			clients <- connection
		}

		return connection, err
	}
	changed, done, _ := startLinuxDNSWatch(t, source)
	awaitLinuxDNSChange(t, changed, done)

	if err := (<-clients).Close(); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("disconnect reported success")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("disconnect did not end watch")
	}
}

func TestLinuxDNSRouteNotifications(t *testing.T) {
	t.Parallel()

	source, server := resolvedFixture(t)
	if _, err := server.ReleaseName(resolvedService); err != nil {
		t.Fatal(err)
	}

	state, err := source.read(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	service := &dnsService{gate: newGate("hostnames")}
	service.publish(state)
	source.published = service.publishedSnapshot

	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = unix.Close(pair[0]); _ = unix.Close(pair[1]) })

	source.routeSocket = func() (int, error) { return unix.Dup(pair[0]) }
	changed, done, cancel := startLinuxDNSWatch(t, source)
	awaitLinuxDNSChange(t, changed, done)
	// A route multicast datagram invalidates grants even when DNS server addresses stay identical.
	if _, err := unix.Write(pair[1], []byte{16, 0, 0, 0, 24, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}); err != nil {
		t.Fatal(err)
	}

	awaitLinuxDNSChange(t, changed, done)
	cancel()

	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestLinuxDNSResolverInterface(t *testing.T) {
	t.Parallel()

	iface, err := resolverInterface(netip.MustParseAddr("127.0.0.1"))
	if err != nil {
		t.Fatal(err)
	}

	if iface.Attrs().Name != "lo" {
		t.Fatalf("loopback route = %s", iface.Attrs().Name)
	}
}

func TestLinuxDNSBindInterface(t *testing.T) {
	t.Parallel()

	iface, err := net.InterfaceByName("lo")
	if err != nil {
		t.Fatal(err)
	}

	previous := false
	dialer := &net.Dialer{Control: func(_, _ string, _ syscall.RawConn) error { previous = true; return nil }}
	bindDNSInterface(dialer, iface.Index)

	connection, err := dialer.DialContext(t.Context(), "udp4", "127.0.0.1:53")
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()

	udp, ok := connection.(*net.UDPConn)
	if !ok {
		t.Fatal("not a UDP socket")
	}

	raw, err := udp.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}

	var (
		device    string
		socketErr error
	)

	if err := raw.Control(func(fd uintptr) {
		device, socketErr = unix.GetsockoptString(int(fd), unix.SOL_SOCKET, unix.SO_BINDTODEVICE)
	}); err != nil {
		t.Fatal(err)
	}

	if socketErr != nil {
		t.Fatal(socketErr)
	}

	if device != "lo" {
		t.Fatalf("bound device = %q, want lo", device)
	}

	if !previous {
		t.Fatal("prior socket control lost")
	}
}

func TestLinuxDNSWatchCanceled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err := watchSysDNS(ctx, func() { t.Error("callback after cancellation") }, nil); err != nil {
		t.Fatal(err)
	}
}

func TestLinuxDNSReadTransportDeadline(t *testing.T) {
	t.Parallel()
	source, _ := resolvedFixture(t)
	path := filepath.Join(t.TempDir(), "stalled-bus")

	listener, err := new(net.ListenConfig).Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	accepted := make(chan net.Conn, 1)

	go func() {
		connection, err := listener.Accept()
		if err == nil {
			accepted <- connection
		}
	}()

	source.connect = func(ctx context.Context) (*dbus.Conn, error) {
		return dbus.Connect("unix:path="+path, dbus.WithContext(ctx))
	}

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()

	done := make(chan error, 1)

	go func() { _, err := source.read(ctx); done <- err }()

	select {
	case connection := <-accepted:
		defer connection.Close()
	case <-time.After(time.Second):
		t.Fatal("bus socket was not accepted")
	}

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("stalled bus returned a snapshot")
		}
	case <-time.After(time.Second):
		t.Fatal("bus transport ignored context deadline")
	}
}

func TestLinuxDNSWatchInitialFileFailure(t *testing.T) {
	t.Parallel()

	source, server := resolvedFixture(t)
	if _, err := server.ReleaseName(resolvedService); err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(source.path); err != nil {
		t.Fatal(err)
	}

	changed, done, cancel := startLinuxDNSWatch(t, source)
	awaitLinuxDNSChange(t, changed, done)

	if _, err := source.read(t.Context()); err == nil {
		t.Fatal("missing file succeeded")
	}

	if err := os.WriteFile(source.path, []byte("nameserver 127.0.0.3\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	awaitLinuxDNSChange(t, changed, done)

	state, err := source.read(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if len(state.Default.Servers) != 1 || state.Default.Servers[0].String() != "127.0.0.3:53" {
		t.Fatalf("recovery = %+v", state)
	}

	cancel()

	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestResolvedSourceIdentity(t *testing.T) {
	t.Parallel()
	source, server := resolvedFixture(t)

	type extendedDNS struct {
		Index   int32
		Family  int32
		Address []byte
		Port    uint16
		Name    string
	}

	servers := []resolvedDNS{{0, 2, []byte{192, 0, 2, 53}}, {0, 2, []byte{192, 0, 2, 54}}}
	domains := []resolvedDomain{{7, linuxTestDomain, true}, {8, "office.example", false}}
	extended := []extendedDNS{{7, 2, []byte{192, 0, 2, 53}, 1053, "vpn.example"}}

	// Each published table owns its slices until all D-Bus replies finish encoding.
	publish := func() {
		t.Helper()

		_, err := prop.Export(server, resolvedPath, prop.Map{resolvedManager: {
			resolvedDNSProperty:     {Value: slices.Clone(servers)},
			resolvedDomainsProperty: {Value: slices.Clone(domains)},
			"DNSEx":                 {Value: slices.Clone(extended)},
		}})
		if err != nil {
			t.Fatal(err)
		}
	}
	publish()

	read := func() dnsSnapshot {
		t.Helper()

		state, err := source.read(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		return state
	}

	first := read()
	if len(first.Default.Servers) != 1 || first.Default.Servers[0].String() != "127.0.0.53:53" {
		t.Fatalf("default = %v", first.Default)
	}

	if !reflect.DeepEqual(first, read()) {
		t.Fatal("repeated discovery changed snapshot")
	}

	slices.Reverse(servers)
	slices.Reverse(domains)
	publish()

	if !reflect.DeepEqual(first, read()) {
		t.Fatal("property ordering changed effective snapshot")
	}

	servers[0].Address = []byte{192, 0, 2, 55}

	publish()

	changed := read()
	if reflect.DeepEqual(first, changed) || !reflect.DeepEqual(first.Default, changed.Default) {
		t.Fatal("upstream change behind the same stub did not change identity")
	}

	extended[0].Port = 2053

	publish()

	portChanged := read()
	if reflect.DeepEqual(changed, portChanged) {
		t.Fatal("DNSEx port change did not change identity")
	}

	domains[0].Index = 9

	publish()

	if reflect.DeepEqual(portChanged, read()) {
		t.Fatal("domain link change did not change identity")
	}
}

func TestLinuxDNSWatchSilentDomains(t *testing.T) {
	t.Parallel()
	source, server := resolvedFixture(t)
	publish := func(domains []resolvedDomain) {
		t.Helper()

		_, err := prop.Export(server, resolvedPath, prop.Map{resolvedManager: {
			resolvedDomainsProperty: {Value: domains},
			resolvedDNSProperty:     {Value: []resolvedDNS{}},
		}})
		if err != nil {
			t.Fatal(err)
		}
	}
	publish([]resolvedDomain{})

	service := &dnsService{gate: newGate("hostnames")}

	initial, err := source.read(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	service.publish(initial)
	source.published = service.publishedSnapshot
	before := linuxDNSFileState(source.path)
	changed, done, cancel := startLinuxDNSWatch(t, source)
	awaitLinuxDNSChange(t, changed, done)

	// resolved changes route-only domains without a signal or a resolv.conf update.
	publish([]resolvedDomain{{7, "split.example.com", true}})
	awaitLinuxDNSChange(t, changed, done)

	state, err := source.read(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if chooseRoute(vm.DNS{Mode: linuxTestAuto}, state, "answer.split.example.com").Public {
		t.Fatal("silent domain change did not reach discovery")
	}

	if linuxDNSFileState(source.path) != before {
		t.Fatal("fixture changed resolv.conf")
	}

	service.publish(state)
	publish([]resolvedDomain{{7, "split.example.com", true}})

	select {
	case <-changed:
		t.Fatal("unchanged snapshot triggered reconciliation")
	case err := <-done:
		t.Fatalf("watch stopped: %v", err)
	case <-time.After(1200 * time.Millisecond):
	}

	cancel()

	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestLinuxDNSWatchReconcileCanceled(t *testing.T) {
	t.Parallel()
	source, server := resolvedFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})

	t.Cleanup(func() { close(release) })

	if err := server.ExportMethodTable(map[string]any{
		resolvedGetAllMethod: func(_ string) (map[string]dbus.Variant, *dbus.Error) {
			select {
			case entered <- struct{}{}:
			case <-release:
			}

			<-release

			return map[string]dbus.Variant{
				resolvedDomainsProperty: dbus.MakeVariant([]resolvedDomain{}),
				resolvedDNSProperty:     dbus.MakeVariant([]resolvedDNS{}),
			}, nil
		},
	}, resolvedPath, "org.freedesktop.DBus.Properties"); err != nil {
		t.Fatal(err)
	}

	changed, done, cancel := startLinuxDNSWatch(t, source)
	awaitLinuxDNSChange(t, changed, done)

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("reconciliation did not read resolved")
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("blocked reconciliation ignored cancellation")
	}
}
