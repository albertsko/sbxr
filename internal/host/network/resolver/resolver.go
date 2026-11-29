// Package resolver forwards and filters DNS queries for one host VM.
package resolver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/albertsko/sbxr/internal/host/network/stack"
	"github.com/miekg/dns"
)

const (
	defaultQueryTimeout = 5 * time.Second
	maxDNSWireSize      = 65535
)

var (
	// ErrNoUpstreams indicates that the physical host has no DNS servers.
	ErrNoUpstreams = errors.New("no DNS upstreams")
	// ErrInvalidResponse indicates that an upstream returned a response that
	// does not answer the forwarded question.
	ErrInvalidResponse = errors.New("invalid DNS response")
)

// Options configures a Resolver.
type Options struct {
	Host            string
	DecideName      func(name string) (allow bool, reason, rule string)
	DecideAddr      func(addr netip.Addr) (allow bool, reason, rule string)
	Upstreams       func(ctx context.Context, name string) ([]netip.AddrPort, error)
	SelectUpstreams func(ctx context.Context, name string) (Selection, error)
	OnRefused       func(name string, qtype uint16, reason, rule string)
	Clock           func() time.Time
	Logger          *slog.Logger
}

// Resolver forwards DNS queries and records the answers it served.
type Resolver struct {
	decideName      func(name string) (allow bool, reason, rule string)
	decideAddr      func(addr netip.Addr) (allow bool, reason, rule string)
	selectUpstreams func(ctx context.Context, name string) (Selection, error)
	onRefused       func(name string, qtype uint16, reason, rule string)
	adapter         wireAdapter
	bindings        *bindingStore
}

// New returns a resolver for one host VM.
func New(opts Options) (*Resolver, error) {
	if strings.TrimSpace(opts.Host) == "" {
		return nil, errors.New("resolver host is empty")
	}

	if opts.DecideName == nil {
		return nil, errors.New("resolver name decision function is nil")
	}

	if opts.DecideAddr == nil {
		return nil, errors.New("resolver address decision function is nil")
	}

	if opts.Upstreams == nil && opts.SelectUpstreams == nil {
		return nil, errors.New("resolver upstream selector is nil")
	}

	if opts.Upstreams != nil && opts.SelectUpstreams != nil {
		return nil, errors.New("resolver has both legacy and generation-aware upstream selectors")
	}

	clock := opts.Clock
	if clock == nil {
		clock = time.Now
	}

	onRefused := opts.OnRefused
	if onRefused == nil {
		onRefused = func(string, uint16, string, string) {}
	}

	selectUpstreams := opts.SelectUpstreams
	if selectUpstreams == nil {
		selectUpstreams = func(ctx context.Context, name string) (Selection, error) {
			servers, err := opts.Upstreams(ctx, name)
			return Selection{Servers: servers, Generation: 0}, err
		}
	}

	return &Resolver{
		decideName:      opts.DecideName,
		decideAddr:      opts.DecideAddr,
		selectUpstreams: selectUpstreams,
		onRefused:       onRefused,
		adapter:         newWireAdapter(),
		bindings:        newBindingStore(clock, maxBindingEntries),
	}, nil
}

// Resolve forwards one intercepted DNS query.
func (r *Resolver) Resolve(ctx context.Context, query stack.DNSQuery) ([]byte, error) {
	request := new(dns.Msg)
	if err := request.Unpack(query.Message); err != nil {
		return nil, fmt.Errorf("unpack DNS query: %w", err)
	}

	if err := validateRequest(request); err != nil {
		return nil, err
	}

	question := request.Question[0]
	name := canonicalName(question.Name)

	nameAllowed, nameReason, nameRule := r.decideName(name)
	if hardDeny(nameAllowed, nameReason) {
		return r.refuse(request, name, question.Qtype, nameReason, nameRule)
	}

	queryCtx, cancel := context.WithTimeout(ctx, defaultQueryTimeout)
	defer cancel()

	selection, err := r.selectUpstreams(queryCtx, name)
	if err != nil {
		return nil, fmt.Errorf("select DNS upstreams for %s: %w", name, err)
	}

	selection.Servers = slices.Clone(selection.Servers)

	if len(selection.Servers) == 0 {
		return nil, ErrNoUpstreams
	}

	if !r.bindings.ensureGeneration(selection.Generation) {
		return nil, ErrGenerationChanged
	}

	response, err := r.exchange(queryCtx, request, selection.Servers)
	if err != nil {
		return nil, err
	}

	result := filterAnswer(response, question, nameDecision{
		allow:  nameAllowed,
		reason: nameReason,
		rule:   nameRule,
	}, r.decideName, r.decideAddr)
	if result.refused {
		return r.refuse(request, name, question.Qtype, result.reason, result.rule)
	}

	if result.err != nil {
		return nil, result.err
	}

	wire, err := response.Pack()
	if err != nil {
		return nil, fmt.Errorf("pack DNS response: %w", err)
	}

	if len(wire) > maxDNSWireSize {
		return nil, fmt.Errorf("%w: packed response has %d bytes", ErrInvalidResponse, len(wire))
	}

	check := new(dns.Msg)
	if err := check.Unpack(wire); err != nil {
		return nil, fmt.Errorf("%w: unpack packed response: %w", ErrInvalidResponse, err)
	}

	current, err := r.selectUpstreams(queryCtx, name)
	if err != nil {
		return nil, fmt.Errorf("recheck DNS upstreams for %s: %w", name, err)
	}

	if current.Generation != selection.Generation {
		r.bindings.ensureGeneration(current.Generation)

		return nil, ErrGenerationChanged
	}

	if !r.bindings.addForGeneration(
		selection.Generation,
		result.names,
		result.addresses,
		result.ttl,
	) {
		return nil, ErrGenerationChanged
	}

	return wire, nil
}

func (r *Resolver) exchange(
	ctx context.Context,
	request *dns.Msg,
	upstreams []netip.AddrPort,
) (*dns.Msg, error) {
	var errs []error

	for _, upstream := range upstreams {
		if !upstream.IsValid() {
			errs = append(errs, fmt.Errorf("DNS upstream %s is invalid", upstream))
			continue
		}

		response, err := r.adapter.exchange(ctx, request, upstream)
		if err != nil {
			errs = append(errs, fmt.Errorf("query DNS upstream %s: %w", upstream, err))
			continue
		}

		if err := validateResponse(request, response); err != nil {
			errs = append(errs, fmt.Errorf("validate DNS response from %s: %w", upstream, err))
			continue
		}

		return response, nil
	}

	return nil, errors.Join(errs...)
}

func (r *Resolver) refuse(
	request *dns.Msg,
	name string,
	qtype uint16,
	reason string,
	rule string,
) ([]byte, error) {
	r.onRefused(name, qtype, reason, rule)

	response := new(dns.Msg)
	response.SetRcode(request, dns.RcodeRefused)
	response.RecursionAvailable = true

	wire, err := response.Pack()
	if err != nil {
		return nil, fmt.Errorf("pack refused DNS response: %w", err)
	}

	return wire, nil
}

// NamesFor returns the unexpired names bound to addr in lexical order.
func (r *Resolver) NamesFor(addr netip.Addr) []string {
	return r.bindings.namesFor(addr.Unmap())
}

// Bound reports whether name is currently bound to addr.
func (r *Resolver) Bound(name string, addr netip.Addr) bool {
	return r.bindings.bound(canonicalName(name), addr.Unmap())
}

// Flush removes every DNS binding.
func (r *Resolver) Flush() {
	r.bindings.flush()
}

// Refresh advances the effective resolver generation and flushes old bindings.
//
// Refresh returns false for a stale generation.
func (r *Resolver) Refresh(generation Generation) bool {
	return r.bindings.ensureGeneration(generation)
}

// Generation returns the latest resolver generation observed by this resolver.
func (r *Resolver) Generation() Generation {
	return r.bindings.currentGeneration()
}

func validateRequest(request *dns.Msg) error {
	if request.Response {
		return errors.New("DNS query has the response bit set")
	}

	if request.Opcode != dns.OpcodeQuery {
		return fmt.Errorf("unsupported DNS opcode %d", request.Opcode)
	}

	if len(request.Question) != 1 {
		return fmt.Errorf("DNS query has %d questions, want 1", len(request.Question))
	}

	if request.Question[0].Qclass != dns.ClassINET {
		return fmt.Errorf("unsupported DNS class %d", request.Question[0].Qclass)
	}

	return nil
}

func validateResponse(request, response *dns.Msg) error {
	if response == nil {
		return fmt.Errorf("%w: nil message", ErrInvalidResponse)
	}

	if !response.Response {
		return fmt.Errorf("%w: response bit is clear", ErrInvalidResponse)
	}

	if response.Id != request.Id {
		return fmt.Errorf("%w: ID %d does not match %d", ErrInvalidResponse, response.Id, request.Id)
	}

	if response.Truncated {
		return fmt.Errorf("%w: TCP response is truncated", ErrInvalidResponse)
	}

	if len(response.Question) != 1 {
		return fmt.Errorf("%w: response has %d questions", ErrInvalidResponse, len(response.Question))
	}

	got := response.Question[0]

	want := request.Question[0]
	if canonicalName(got.Name) != canonicalName(want.Name) ||
		got.Qtype != want.Qtype ||
		got.Qclass != want.Qclass {
		return fmt.Errorf("%w: response question does not match query", ErrInvalidResponse)
	}

	return nil
}

func canonicalName(name string) string {
	return strings.TrimSuffix(strings.ToLower(dns.Fqdn(name)), ".")
}

func hardDeny(allowed bool, reason string) bool {
	if allowed {
		return false
	}

	return reason != "" && reason != "default_deny" && reason != "unclassified"
}
