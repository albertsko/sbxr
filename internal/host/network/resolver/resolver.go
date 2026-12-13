// Package resolver selects a host or encrypted DNS route for each authorized query.
package resolver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
)

const (
	auto       = "auto"
	host       = "host"
	cloudflare = "cloudflare"
	quad9      = "quad9"
)

// Resolver tracks one VM's DNS routes and invalidates grants when they change.
type Resolver struct {
	client     *http.Client
	discover   func(context.Context) (routes, error)
	invalidate func()
	mu         sync.Mutex
	current    *routes
}

// New constructs a resolver. The callback must not reenter the resolver.
func New(invalidate func()) *Resolver {
	return &Resolver{client: dohClient(), discover: discover, invalidate: invalidate, mu: sync.Mutex{}, current: nil}
}

// Refresh checks for changed host routes before reusing a grant without a DNS query.
func (r *Resolver) Refresh(ctx context.Context) error {
	_, err := r.snapshot(ctx)
	return err
}

func (r *Resolver) snapshot(ctx context.Context) (*routes, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("start DNS discovery: %w", err)
	}

	next, err := r.discover(ctx)
	if ctx.Err() != nil {
		return nil, fmt.Errorf("discover DNS routes: %w", ctx.Err())
	}

	next.failed = err != nil
	if reflect.DeepEqual(r.current, &next) {
		return r.current, nil
	}

	if err != nil {
		slog.WarnContext(ctx, "DNS route discovery failed, using host DNS for auto", "error", err)
	}

	if r.current != nil && r.invalidate != nil {
		r.invalidate()
	}

	r.current = &next

	return r.current, nil
}

// Resolve forwards a single DNS query. The caller selects host for private suffixes.
func (r *Resolver) Resolve(ctx context.Context, route string, packet []byte) ([]byte, error) {
	return r.ResolveSelected(ctx, route, packet, func() {})
}

// ResolveSelected calls selected after route invalidation and before sending the query.
func (r *Resolver) ResolveSelected(ctx context.Context, route string, packet []byte, selected func()) ([]byte, error) {
	var query dns.Msg
	if err := query.Unpack(packet); err != nil {
		return nil, fmt.Errorf("parse DNS query: %w", err)
	}

	if query.Response || query.Opcode != dns.OpcodeQuery || len(query.Question) != 1 || query.Question[0].Qclass != dns.ClassINET {
		return nil, errors.New("expected a single Internet DNS query")
	}

	if route == cloudflare || route == quad9 {
		selected()
		return r.doh(ctx, route, packet, &query)
	}

	if route != auto && route != host {
		return nil, fmt.Errorf("unknown DNS route %q", route)
	}

	table, err := r.snapshot(ctx)
	if err != nil {
		return nil, err
	}

	// A concurrent refresh after snapshot also fails the table check below.
	selected()

	server, local := table.selectServer(strings.ToLower(query.Question[0].Name))

	var reply []byte
	if route == host || local {
		reply, err = hostQuery(ctx, server, &query)
	} else {
		reply, err = r.doh(ctx, auto, packet, &query)
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.current != table {
		return nil, errors.New("DNS routes changed during lookup")
	}

	return reply, err
}

func validate(query, reply *dns.Msg) error {
	if !reply.Response || reply.Id != query.Id || reply.Opcode != query.Opcode || len(reply.Question) != 1 {
		return errors.New("invalid DNS response header")
	}

	want, got := query.Question[0], reply.Question[0]
	if !strings.EqualFold(want.Name, got.Name) || want.Qclass != got.Qclass || want.Qtype != got.Qtype {
		return errors.New("DNS response does not match question")
	}

	return nil
}

func hostQuery(ctx context.Context, server string, query *dns.Msg) ([]byte, error) {
	if server == "" {
		return nativeQuery(ctx, query)
	}

	var client dns.Client

	client.Timeout = 3 * time.Second
	client.UDPSize = dns.MaxMsgSize

	for _, network := range []string{"udp", "tcp"} {
		client.Net = network

		reply, _, err := client.ExchangeContext(ctx, query, server)
		if err != nil {
			return nil, fmt.Errorf("host DNS over %s: %w", network, err)
		}

		if err := validate(query, reply); err != nil {
			return nil, err
		}

		if reply.Truncated && network == "udp" {
			continue
		}

		reply.Compress = true

		return pack(reply)
	}

	return nil, errors.New("no DNS transport available")
}

func pack(reply *dns.Msg) ([]byte, error) {
	packet, err := reply.Pack()
	if err != nil {
		return nil, fmt.Errorf("encode DNS response: %w", err)
	}

	return packet, nil
}
