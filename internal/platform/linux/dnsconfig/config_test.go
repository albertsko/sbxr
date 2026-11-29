package dnsconfig

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const privateDomain = "private.test"

func TestParseResolvConf(t *testing.T) {
	t.Parallel()

	config, err := parse(strings.NewReader(`
# generated
nameserver 192.0.2.1
nameserver 2001:db8::53
nameserver 192.0.2.1 # duplicate
search example.test
options edns0
`))
	if err != nil {
		t.Fatal(err)
	}

	want := []netip.AddrPort{
		netip.MustParseAddrPort("192.0.2.1:53"),
		netip.MustParseAddrPort("[2001:db8::53]:53"),
	}
	if !slices.Equal(config.Default, want) {
		t.Errorf("servers = %v, want %v", config.Default, want)
	}
}

func TestReadPathsUsesSystemdResolvedRealServers(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	resolvPath := filepath.Join(dir, "resolv.conf")
	resolvedPath := filepath.Join(dir, "systemd-resolv.conf")

	writeFile(t, resolvPath, "nameserver 127.0.0.53\n")
	writeFile(t, resolvedPath, "nameserver 192.0.2.53\n")

	config, err := readPaths(resolvPath, resolvedPath)
	if err != nil {
		t.Fatal(err)
	}

	want := []netip.AddrPort{netip.MustParseAddrPort("192.0.2.53:53")}
	if !slices.Equal(config.Default, want) {
		t.Errorf("servers = %v, want %v", config.Default, want)
	}

	if err := os.Remove(resolvedPath); err != nil {
		t.Fatal(err)
	}

	config, err = readPaths(resolvPath, resolvedPath)
	if err != nil {
		t.Fatal(err)
	}

	stub := []netip.AddrPort{netip.MustParseAddrPort("127.0.0.53:53")}
	if !slices.Equal(config.Default, stub) {
		t.Errorf("servers without resolved file = %v, want %v", config.Default, stub)
	}
}

func TestReadPathsFollowsSymlink(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	target := filepath.Join(dir, "target.conf")
	path := filepath.Join(dir, "resolv.conf")

	writeFile(t, target, "nameserver 192.0.2.54\n")

	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}

	config, err := readPaths(path, filepath.Join(dir, "missing"))
	if err != nil {
		t.Fatal(err)
	}

	want := []netip.AddrPort{netip.MustParseAddrPort("192.0.2.54:53")}
	if !slices.Equal(config.Default, want) {
		t.Errorf("servers = %v, want %v", config.Default, want)
	}
}

func TestWatchPathDetectsAtomicTargetReplacement(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	target := filepath.Join(dir, "target.conf")
	path := filepath.Join(dir, "resolv.conf")

	writeFile(t, target, "nameserver 192.0.2.55\n")

	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	changed := make(chan struct{}, 1)
	watchDone := make(chan error, 1)

	ready := make(chan struct{})
	go func() {
		watchDone <- watchPathReady(
			ctx,
			path,
			filepath.Join(dir, "missing"),
			func() { changed <- struct{}{} },
			ready,
		)
	}()

	<-ready

	replacement := filepath.Join(dir, "replacement.conf")
	writeFile(t, replacement, "nameserver 192.0.2.56\n")

	if err := os.Rename(replacement, target); err != nil {
		t.Fatal(err)
	}

	select {
	case <-changed:
	case err := <-watchDone:
		t.Fatalf("watch ended before replacement notification: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for replacement notification")
	}

	cancel()

	select {
	case err := <-watchDone:
		if err != nil {
			t.Fatalf("watch returned an error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for watch shutdown")
	}
}

func TestWatchPathReportsFailureAndRecovery(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	target := filepath.Join(dir, "target.conf")
	path := filepath.Join(dir, "resolv.conf")

	writeFile(t, target, "nameserver 192.0.2.57\n")

	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	changed := make(chan struct{}, 2)
	watchDone := make(chan error, 1)
	ready := make(chan struct{})

	go func() {
		watchDone <- watchPathReady(
			ctx,
			path,
			filepath.Join(dir, "missing"),
			func() { changed <- struct{}{} },
			ready,
		)
	}()

	<-ready

	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}

	waitForWatchChange(t, changed, watchDone, "read failure")

	writeFile(t, target, "nameserver 192.0.2.58\n")

	waitForWatchChange(t, changed, watchDone, "read recovery")

	cancel()

	select {
	case err := <-watchDone:
		if err != nil {
			t.Fatalf("watch returned an error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for watch shutdown")
	}
}

func TestWatchPathRetriesInitialReadFailure(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	target := filepath.Join(dir, "target.conf")
	path := filepath.Join(dir, "resolv.conf")

	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	changed := make(chan struct{}, 2)
	watchDone := make(chan error, 1)
	ready := make(chan struct{})

	go func() {
		watchDone <- watchPathReady(
			ctx,
			path,
			filepath.Join(dir, "missing"),
			func() { changed <- struct{}{} },
			ready,
		)
	}()

	<-ready

	waitForWatchChange(t, changed, watchDone, "initial read failure")

	writeFile(t, target, "nameserver 192.0.2.59\n")

	waitForWatchChange(t, changed, watchDone, "initial read recovery")

	cancel()

	select {
	case err := <-watchDone:
		if err != nil {
			t.Fatalf("watch returned an error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for watch shutdown")
	}
}

func TestServersForUsesLongestScopeWithoutDefaultLeak(t *testing.T) {
	t.Parallel()

	defaultServer := netip.MustParseAddrPort("192.0.2.1:53")
	privateServer := netip.MustParseAddrPort("192.0.2.2:53")
	config := Config{
		Default: []netip.AddrPort{defaultServer},
		Scoped: []Scope{
			{
				Domains: []string{privateDomain},
				Servers: []netip.AddrPort{privateServer},
				Order:   0,
			},
			{
				Domains: []string{"empty.private.test"},
				Servers: nil,
				Order:   0,
			},
		},
	}

	if got := config.ServersFor("host.private.test"); !slices.Equal(
		got,
		[]netip.AddrPort{privateServer},
	) {
		t.Errorf("private servers = %v, want %v", got, privateServer)
	}

	if got := config.ServersFor("host.empty.private.test"); len(got) != 0 {
		t.Errorf("empty private scope leaked to servers %v", got)
	}

	if got := config.ServersFor("public.test"); !slices.Equal(
		got,
		[]netip.AddrPort{defaultServer},
	) {
		t.Errorf("default servers = %v, want %v", got, defaultServer)
	}
}

func TestParseRejectsInvalidNameserver(t *testing.T) {
	t.Parallel()

	_, err := parse(strings.NewReader("nameserver not-an-address\n"))
	if err == nil {
		t.Fatal("parse succeeded, want an error")
	}

	if errors.Is(err, os.ErrNotExist) {
		t.Fatalf("parse error = %v, want address error", err)
	}
}

func TestConfigsEqualIncludesScopedResolvers(t *testing.T) {
	t.Parallel()

	defaultServer := netip.MustParseAddrPort("192.0.2.1:53")
	scopedServer := netip.MustParseAddrPort("192.0.2.2:53")
	left := Config{
		Default: []netip.AddrPort{defaultServer},
		Scoped: []Scope{{
			Domains: []string{privateDomain},
			Servers: []netip.AddrPort{scopedServer},
			Order:   0,
		}},
	}
	right := Config{
		Default: []netip.AddrPort{defaultServer},
		Scoped: []Scope{{
			Domains: []string{privateDomain},
			Servers: []netip.AddrPort{scopedServer},
			Order:   0,
		}},
	}

	if !configsEqual(left, right) {
		t.Fatal("identical scoped configurations compare unequal")
	}

	right.Scoped[0].Servers[0] = netip.MustParseAddrPort("192.0.2.3:53")

	if configsEqual(left, right) {
		t.Fatal("scoped server change compares equal")
	}
}

func writeFile(t *testing.T, path, contents string) {
	t.Helper()

	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func waitForWatchChange(
	t *testing.T,
	changed <-chan struct{},
	watchDone <-chan error,
	transition string,
) {
	t.Helper()

	select {
	case <-changed:
	case err := <-watchDone:
		t.Fatalf("watch ended before %s notification: %v", transition, err)
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s notification", transition)
	}
}
