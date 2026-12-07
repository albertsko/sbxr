package network

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"github.com/albertsko/sbxr/internal/vm"
)

func TestLinuxDNSKernelLinkType(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		link netlink.Link
		vpn  bool
	}{
		{"renamed TUN", &netlink.Tuntap{Name: "corp0", Index: 7}, true},
		{"ordinary device with tunnel name", &netlink.Device{Name: "tun-lan", Index: 7, EncapType: "ether"}, false},
		{"renamed WireGuard", &netlink.Wireguard{Name: "corp1", Index: 7}, true},
		{"PPP hardware type", &netlink.Device{Name: "corp2", Index: 7, EncapType: "ppp"}, true},
		{"untyped point to point", &netlink.Device{Name: "corp3", Index: 7, EncapType: "none"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			source, server := resolvedFixture(t)
			if _, err := server.ReleaseName(resolvedService); err != nil {
				t.Fatal(err)
			}

			source.lookup = func(netip.Addr) (netlink.Link, error) { return tc.link, nil }

			state, err := source.read(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if state.VPNDefault != tc.vpn {
				t.Fatalf(
					"VPNDefault for %s (%s) = %v, want %v",
					tc.link.Attrs().Name,
					tc.link.Type(),
					state.VPNDefault,
					tc.vpn,
				)
			}

			if chooseRoute(vm.DNS{Mode: linuxTestAuto}, state, "outside.example").Public == tc.vpn {
				t.Fatal("wrong route for unrelated name")
			}
		})
	}
}

func TestLinuxDNSRuleGroups(t *testing.T) {
	t.Parallel()

	fd, err := openLinuxDNSRoutes()
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)

	address, err := unix.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}

	groups, ok := address.(*unix.SockaddrNetlink)
	if !ok {
		t.Fatalf("not netlink: %T", address)
	}

	for _, group := range []uint{unix.RTNLGRP_IPV4_RULE, unix.RTNLGRP_IPV6_RULE} {
		if groups.Groups&(1<<(group-1)) == 0 {
			t.Errorf("route socket does not join rule group %d", group)
		}
	}
}

func TestLinuxDNSRouteBurst(t *testing.T) {
	t.Parallel()

	pair := linuxDNSQuietSocket(t)
	for range 4 {
		if _, err := unix.Write(pair[1], []byte{1}); err != nil {
			t.Fatal(err)
		}
	}

	buffer := make([]byte, 8192)

	changed, err := pollLinuxDNSRoutes(t.Context(), pair[0], buffer, unix.Read)
	if err != nil || !changed {
		t.Fatalf("first drain = %v, %v", changed, err)
	}

	changed, err = pollLinuxDNSRoutes(t.Context(), pair[0], buffer, unix.Read)
	if err != nil || changed {
		t.Fatalf("burst left stale notifications: %v, %v", changed, err)
	}
}

func linuxDNSQuietSocket(t *testing.T) [2]int {
	t.Helper()

	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM|unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = unix.Close(pair[0]); _ = unix.Close(pair[1]) })

	return pair
}

//nolint:paralleltest // Rule changes share the network namespace and must not satisfy another test's notification wait.
func TestLinuxDNSRuleMutation(t *testing.T) {
	for _, family := range []int{unix.AF_INET, unix.AF_INET6} {
		t.Run(fmt.Sprint(family), func(t *testing.T) {
			linuxDNSPrivateNamespace(t)

			routeFD, err := openLinuxDNSRoutes()
			if err != nil {
				t.Fatal(err)
			}
			defer unix.Close(routeFD)

			source, _ := resolvedFixture(t)
			source.routeSocket = func() (int, error) { return unix.Dup(routeFD) }
			changed, done, cancel := startLinuxDNSWatch(t, source)
			awaitLinuxDNSChange(t, changed, done)

			rule := linuxDNSTestRule(family)
			if err := netlink.RuleAdd(rule); errors.Is(err, unix.EPERM) {
				t.Skip("requires CAP_NET_ADMIN for real policy-rule mutation")
			} else if err != nil {
				t.Fatal(err)
			}

			t.Cleanup(func() { _ = netlink.RuleDel(rule) })
			awaitLinuxDNSChange(t, changed, done)
			cancel()

			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func linuxDNSTestRule(family int) *netlink.Rule {
	rule := netlink.NewRule()
	rule.Family = family
	rule.Priority = 32000
	rule.Table = 254

	rule.Dst = &net.IPNet{IP: net.IPv4(198, 18, 0, 6), Mask: net.CIDRMask(32, 32)}
	if family == unix.AF_INET6 {
		rule.Dst = &net.IPNet{IP: net.ParseIP("2001:db8::6"), Mask: net.CIDRMask(128, 128)}
	}

	return rule
}

//nolint:paralleltest // Keep rule bursts separate from the rule-mutation notification test.
func TestLinuxDNSRouteOverflow(t *testing.T) {
	linuxDNSPrivateNamespace(t)

	fd, err := openLinuxDNSRoutes()
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)

	if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_RCVBUF, 4096); err != nil {
		t.Fatal(err)
	}

	rule := linuxDNSTestRule(unix.AF_INET)

	for range 256 {
		if err := netlink.RuleAdd(rule); errors.Is(err, unix.EPERM) {
			t.Skip("requires CAP_NET_ADMIN to overflow real rule notifications")
		} else if err != nil {
			t.Fatal(err)
		}

		if err := netlink.RuleDel(rule); err != nil {
			t.Fatal(err)
		}
	}

	buffer := make([]byte, 8192)

	changed, err := pollLinuxDNSRoutes(t.Context(), fd, buffer, unix.Read)
	if err != nil || !changed {
		t.Fatalf("overflow must resync without stopping: %v, %v", changed, err)
	}

	changed, err = pollLinuxDNSRoutes(t.Context(), fd, buffer, unix.Read)
	if err != nil || changed {
		t.Fatalf("overflow left stale notifications: %v, %v", changed, err)
	}
}

type closingDNSSignals struct{ channels chan chan<- *dbus.Signal }

func (handler *closingDNSSignals) AddSignal(channel chan<- *dbus.Signal) { handler.channels <- channel }
func (*closingDNSSignals) RemoveSignal(chan<- *dbus.Signal)              {}
func (*closingDNSSignals) DeliverSignal(string, string, *dbus.Signal)    {}

func TestLinuxDNSWatchCanceledSignalClose(t *testing.T) {
	t.Parallel()

	handler := &closingDNSSignals{channels: make(chan chan<- *dbus.Signal, 1)}

	source, _ := resolvedFixture(t, dbus.WithSignalHandler(handler))
	for range 40 {
		ctx, cancel := context.WithCancel(t.Context())
		err := source.watch(ctx, func() { cancel(); close(<-handler.channels) })

		cancel()

		if err != nil {
			t.Fatalf("canceled watch with closed signals: %v", err)
		}
	}
}

//nolint:paralleltest // These kernel fixtures use the same test subnet and interface names.
func TestLinuxDNSRenamedKernelLinks(t *testing.T) {
	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}

	capabilities := [2]unix.CapUserData{}
	if err := unix.Capget(&header, &capabilities[0]); err != nil {
		t.Fatal(err)
	}

	if capabilities[0].Effective&(1<<unix.CAP_NET_ADMIN) == 0 {
		t.Skip("requires CAP_NET_ADMIN for kernel interface fixtures")
	}

	if _, err := os.Stat("/dev/net/tun"); errors.Is(err, os.ErrNotExist) {
		t.Skip("requires /dev/net/tun for the renamed TUN fixture")
	}

	for _, tc := range []struct {
		link netlink.Link
		vpn  bool
	}{
		{&netlink.Dummy{Name: "tun-lan"}, false},
		{&netlink.Tuntap{Name: "corp0", Mode: netlink.TUNTAP_MODE_TUN}, true},
	} {
		t.Run(tc.link.Attrs().Name, func(t *testing.T) {
			linuxDNSPrivateNamespace(t)

			if err := netlink.LinkAdd(tc.link); errors.Is(err, unix.EPERM) {
				t.Skip("requires CAP_NET_ADMIN for kernel interface fixtures")
			} else if err != nil {
				t.Fatal(err)
			}

			t.Cleanup(func() { _ = netlink.LinkDel(tc.link) })

			address := &netlink.Addr{IPNet: &net.IPNet{IP: net.IPv4(198, 18, 6, 1), Mask: net.CIDRMask(24, 32)}}
			if err := netlink.AddrAdd(tc.link, address); err != nil {
				t.Fatal(err)
			}

			if err := netlink.LinkSetUp(tc.link); err != nil {
				t.Fatal(err)
			}

			source, server := resolvedFixture(t)
			if _, err := server.ReleaseName(resolvedService); err != nil {
				t.Fatal(err)
			}

			source.lookup = resolverInterface
			if err := os.WriteFile(source.path, []byte("nameserver 198.18.6.53\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			state, err := source.read(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if state.VPNDefault != tc.vpn {
				t.Fatalf("kernel link %s: VPNDefault = %v, want %v", tc.link.Attrs().Name, state.VPNDefault, tc.vpn)
			}
		})
	}
}

func linuxDNSPrivateNamespace(t *testing.T) {
	t.Helper()
	runtime.LockOSThread()

	original, err := unix.Open("/proc/thread-self/ns/net", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		runtime.UnlockOSThread()
		t.Fatal(err)
	}

	if err := unix.Unshare(unix.CLONE_NEWNET); err != nil {
		_ = unix.Close(original)

		runtime.UnlockOSThread()

		if errors.Is(err, unix.EPERM) {
			t.Skip("requires CAP_SYS_ADMIN to isolate kernel mutations in a private network namespace")
		}

		t.Fatal(err)
	}

	t.Cleanup(func() {
		defer unix.Close(original)

		if err := unix.Setns(original, unix.CLONE_NEWNET); err != nil {
			t.Errorf("restore network namespace: %v", err)
			return // Keep the thread locked so Go discards it instead of scheduling work in the test namespace.
		}

		runtime.UnlockOSThread()
	})
}

func TestLinuxDNSPrivateNamespace(t *testing.T) {
	t.Parallel()

	before, err := os.Readlink("/proc/thread-self/ns/net")
	if err != nil {
		t.Fatal(err)
	}

	linuxDNSPrivateNamespace(t)

	after, err := os.Readlink("/proc/thread-self/ns/net")
	if err != nil {
		t.Fatal(err)
	}

	if before == after {
		t.Fatal("kernel mutation fixture still uses the caller's network namespace")
	}
}

func TestLinuxDNSContinuousRouteDrain(t *testing.T) {
	t.Parallel()

	pair := linuxDNSQuietSocket(t)
	if _, err := unix.Write(pair[1], []byte{1}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()

	changed, err := pollLinuxDNSRoutes(ctx, pair[0], make([]byte, 8192), linuxDNSContinuousRead(ctx))
	if err != nil || !changed {
		t.Fatalf("continuous route stream postponed refresh: changed=%v err=%v", changed, err)
	}
}

func TestLinuxDNSContinuousRouteWatch(t *testing.T) {
	t.Parallel()
	source, _ := resolvedFixture(t)
	pair := linuxDNSQuietSocket(t)
	source.routeSocket = func() (int, error) { return unix.Dup(pair[0]) }

	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()

	source.readRoute = linuxDNSContinuousRead(ctx)
	callbacks := 0

	err := source.watch(ctx, func() {
		callbacks++
		if callbacks == 1 {
			if _, err := unix.Write(pair[1], []byte{1}); err != nil {
				t.Error(err)
			}
		}

		if callbacks == 2 {
			cancel()
		}
	})
	if err != nil || callbacks != 2 || !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf(
			"continuous traffic blocked refresh/cancellation: callbacks=%d context=%v error=%v",
			callbacks,
			ctx.Err(),
			err,
		)
	}
}

func TestLinuxDNSCanceledRouteDrain(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := pollLinuxDNSRoutes(ctx, -1, make([]byte, 8192), unix.Read); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled drain: %v", err)
	}
}

func linuxDNSContinuousRead(ctx context.Context) func(int, []byte) (int, error) {
	return func(fd int, buffer []byte) (int, error) {
		if err := ctx.Err(); err != nil {
			return 0, fmt.Errorf("continuous fixture deadline: %w", err)
		}

		count, _, err := unix.Recvfrom(fd, buffer, unix.MSG_PEEK|unix.MSG_DONTWAIT)
		if err != nil {
			return count, fmt.Errorf("peek route fixture: %w", err)
		}

		return count, nil
	}
}

func TestLinuxDNSReconcilePublishedState(t *testing.T) {
	t.Parallel()
	source, server := resolvedFixture(t)

	publish := func(domain string) error {
		_, err := prop.Export(server, resolvedPath, prop.Map{resolvedManager: {
			resolvedDomainsProperty: {Value: []resolvedDomain{{7, domain, true}}},
			resolvedDNSProperty:     {Value: []resolvedDNS{}},
		}})
		if err != nil {
			return fmt.Errorf("publish resolved fixture: %w", err)
		}

		return nil
	}
	if err := publish("a.example.com"); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	service := &dnsService{gate: newGate("hostnames")}
	source.published = service.publishedSnapshot
	states := make(chan dnsSnapshot, 8)
	failures := make(chan error, 1)
	done := make(chan error, 1)

	go func() {
		phase := 0
		done <- source.watch(ctx, func() {
			// The watcher sees A, but the consumer reads B before A silently returns.
			if phase == 0 {
				if err := publish("b.example.com"); err != nil {
					failures <- err

					cancel()

					return
				}
			}

			state, err := source.read(ctx)
			if err != nil {
				failures <- err

				cancel()

				return
			}

			service.publish(state)

			if phase == 0 {
				if err := publish("a.example.com"); err != nil {
					failures <- err

					cancel()

					return
				}
			}

			phase++

			states <- state
		})
	}()

	for _, domain := range []string{"b.example.com", "a.example.com"} {
		select {
		case state := <-states:
			if chooseRoute(vm.DNS{Mode: linuxTestAuto}, state, "answer."+domain).Public {
				t.Fatalf("consumer did not publish %s: %+v", domain, state)
			}
		case err := <-failures:
			t.Fatal(err)
		case err := <-done:
			t.Fatalf("watch stopped: %v", err)
		case <-time.After(3 * time.Second):
			t.Fatalf("consumer did not return to %s", domain)
		}
	}

	select {
	case <-states:
		t.Fatal("published snapshot triggered reconciliation")
	case err := <-failures:
		t.Fatal(err)
	case <-time.After(1200 * time.Millisecond):
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("watch did not stop")
	}
}
