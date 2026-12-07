// Package network runs the per-VM host network.
package network

import (
	"context"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/albertsko/sbxr/internal/vm"

	"golang.org/x/sys/unix"
)

// Runtime owns one VM's network and the descriptor passed to libkrun.
type Runtime struct {
	Guest   *os.File
	stack   *Stack
	link    *Endpoint
	dns     *dnsService
	portsMu sync.Mutex
	ports   *publishedPorts
	closed  bool
	close   sync.Once
}

// New creates the all-mode network before the VM starts.
func New(ctx context.Context, egress vm.Egress, config vm.DNS) (*Runtime, error) {
	descriptors, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err != nil {
		return nil, fmt.Errorf("create network pair: %w", err)
	}

	unix.CloseOnExec(descriptors[0])
	unix.CloseOnExec(descriptors[1])
	host := os.NewFile(uintptr(descriptors[0]), "host network")
	guest := os.NewFile(uintptr(descriptors[1]), "guest network")

	defer func() { _ = host.Close() }()

	endpoint, err := newEndpoint(host)
	if err != nil {
		_ = guest.Close()
		return nil, fmt.Errorf("create VM network: %w", err)
	}

	fail := func(err error) (*Runtime, error) {
		endpoint.Close()
		_ = guest.Close()

		return nil, fmt.Errorf("create VM network: %w", err)
	}

	g := newGate(egress.Mode)
	dns := new(dnsService)
	dns.gate, dns.config, dns.public = g, config, newDoHClient()
	dns.config.PrivateDomains = slices.Clone(config.PrivateDomains)
	dns.diagnostic = func(message string) { _, _ = fmt.Fprintln(os.Stderr, message) }
	dns.start(ctx, dnsSource{read: readSysDNS, watch: func(ctx context.Context, changed func()) error {
		return watchSysDNS(ctx, changed, dns.publishedSnapshot)
	}, fallback: readHostDNS, retry: time.Second})

	//nolint:exhaustruct_v5 // Stack supplies forwarding timeouts and limits.
	network, err := newStack(ctx, stackOptions{Link: endpoint, Dialer: g, Resolver: dns})
	if err != nil {
		dns.close()
		return fail(err)
	}

	return &Runtime{
		Guest:   guest,
		stack:   network,
		link:    endpoint,
		dns:     dns,
		portsMu: sync.Mutex{},
		ports:   nil,
		closed:  false,
		close:   sync.Once{},
	}, nil
}

// Close stops network forwarding and releases descriptors.
func (r *Runtime) Close() {
	r.close.Do(func() {
		r.portsMu.Lock()
		r.closed = true
		r.ports.close()
		r.portsMu.Unlock()
		r.dns.close()
		r.stack.Close()
		r.link.Close()
		_ = r.Guest.Close()
	})
}
