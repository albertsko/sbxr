// Package network runs the per-VM host network.
package network

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"

	"github.com/albertsko/sbxr/internal/host/network/link"
	"github.com/albertsko/sbxr/internal/host/network/resolver"
	"github.com/albertsko/sbxr/internal/host/network/stack"
	"golang.org/x/sys/unix"
)

type egressDialer struct{}

func (egressDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	destination, err := netip.ParseAddrPort(address)
	if err != nil {
		return nil, fmt.Errorf("parse egress destination: %w", err)
	}

	ip := destination.Addr().Unmap()
	if ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() ||
		ip == netip.MustParseAddr("fd00:ec2::254") || ip == netip.MustParseAddr("100.100.100.200") {
		return nil, fmt.Errorf("excluded egress destination %s", address)
	}

	conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
	if err != nil {
		return nil, fmt.Errorf("dial egress: %w", err)
	}

	return conn, nil
}

// Runtime owns one VM's network and the descriptor passed to libkrun.
type Runtime struct {
	Guest *os.File
	stack *stack.Stack
	link  *link.Endpoint
}

// New creates the all-mode network before the VM starts.
func New(ctx context.Context) (*Runtime, error) {
	descriptors, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err != nil {
		return nil, fmt.Errorf("create network pair: %w", err)
	}

	unix.CloseOnExec(descriptors[0])
	unix.CloseOnExec(descriptors[1])
	host := os.NewFile(uintptr(descriptors[0]), "host network")
	guest := os.NewFile(uintptr(descriptors[1]), "guest network")

	defer func() { _ = host.Close() }()

	endpoint, err := link.New(link.Options{})
	if err != nil {
		_ = guest.Close()
		return nil, fmt.Errorf("create VM network: %w", err)
	}

	fail := func(err error) (*Runtime, error) {
		endpoint.Close()
		_ = guest.Close()

		return nil, fmt.Errorf("create VM network: %w", err)
	}
	if err := endpoint.AttachDescriptor(host); err != nil {
		return fail(err)
	}

	dns, err := resolver.New(resolver.Options{
		Host:       "sbxr",
		DecideName: func(string) (bool, string, string) { return true, "", "" },
		DecideAddr: func(netip.Addr) (bool, string, string) { return true, "", "" },
		Upstreams:  hostResolvers,
		OnRefused:  nil,
		Clock:      nil,
		Logger:     nil,
	})
	if err != nil {
		return fail(err)
	}

	//nolint:exhaustruct_v5 // Stack supplies forwarding timeouts and limits.
	network, err := stack.New(ctx, stack.Options{Link: endpoint, Dialer: egressDialer{}, Resolver: dns})
	if err != nil {
		return fail(err)
	}

	if err := endpoint.SetState(link.StateActive); err != nil {
		network.Close()
		return fail(err)
	}

	return &Runtime{Guest: guest, stack: network, link: endpoint}, nil
}

// Close stops network forwarding and releases descriptors.
func (r *Runtime) Close() {
	r.stack.Close()
	r.link.Close()
	_ = r.Guest.Close()
}
