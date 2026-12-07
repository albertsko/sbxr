package network

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/albertsko/sbxr/internal/vm"
	"github.com/miekg/dns"
)

type dnsService struct {
	gate         *gate
	config       vm.DNS
	state        dnsSnapshot
	epoch        uint64
	notified     uint64
	watchHealthy bool
	public       *http.Client
	ctx          context.Context
	cancel       context.CancelFunc
	done         chan struct{}
	exchanges    sync.WaitGroup
	closing      bool
	diagnostic   func(string)
}

func (s *dnsService) publish(state dnsSnapshot) bool {
	state = cloneDNSState(state)

	s.gate.mu.Lock()
	defer s.gate.mu.Unlock()

	if reflect.DeepEqual(s.state, state) {
		return false
	}

	s.state = state
	s.epoch++
	clear(s.gate.grants)
	clear(s.gate.names)

	return true
}

func (s *dnsService) publishedSnapshot() dnsSnapshot {
	s.gate.mu.Lock()
	defer s.gate.mu.Unlock()

	return cloneDNSState(s.state)
}

func (s *dnsService) Resolve(ctx context.Context, query DNSQuery, send func([]byte) error) error {
	s.gate.mu.Lock()
	if s.closing {
		s.gate.mu.Unlock()
		return errors.New("DNS service closed")
	}

	s.exchanges.Add(1)

	s.gate.mu.Unlock()
	defer s.exchanges.Done()

	if s.ctx != nil {
		var cancel context.CancelFunc

		ctx, cancel = context.WithCancel(ctx)

		stop := context.AfterFunc(s.ctx, cancel)
		defer stop()
		defer cancel()
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("resolve DNS: %w", err)
	}

	if err := validateDNSWire(query.Message); err != nil {
		return err
	}

	q := new(dns.Msg)
	if err := q.Unpack(query.Message); err != nil {
		return fmt.Errorf("unpack DNS query: %w", err)
	}

	if q.Response || q.Opcode != dns.OpcodeQuery || len(q.Question) != 1 || q.Question[0].Qclass != dns.ClassINET {
		return fmt.Errorf("unsupported DNS question")
	}

	s.gate.mu.Lock()
	epoch := s.epoch
	pending := s.gate.dnsPending
	route := chooseRoute(s.config, s.state, q.Question[0].Name)
	s.gate.mu.Unlock()

	var (
		answer *dns.Msg
		err    error
	)

	switch {
	case pending:
		answer = new(dns.Msg).SetRcode(q, dns.RcodeServerFailure)
	case route.Public:
		answer, err = exchangeDoH(ctx, s.public, q)
	default:
		answer, err = exchangeHost(ctx, route.Host, q)
	}

	if err != nil {
		answer = new(dns.Msg).SetRcode(q, dns.RcodeServerFailure)
	}

	// Serialize delivery and grants with route changes and immediate dials.
	s.gate.mu.Lock()
	defer s.gate.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("deliver DNS: %w", err)
	}

	if epoch != s.epoch || s.gate.dnsPending {
		answer = new(dns.Msg).SetRcode(q, dns.RcodeServerFailure)
	}

	if query.Transport == udpTransport {
		size := 512
		if opt := q.IsEdns0(); opt != nil {
			size = max(size, int(opt.UDPSize()))
		}

		answer.Truncate(size)
	}

	wire, err := answer.Pack()
	if err != nil {
		return fmt.Errorf("pack DNS answer: %w", err)
	}

	if err := send(wire); err != nil {
		return err
	}

	s.gate.rememberLocked(answer, time.Now())

	return nil
}

type dnsSource struct {
	read     func(context.Context) (dnsSnapshot, error)
	watch    func(context.Context, func()) error
	fallback func(context.Context) (dnsScope, error)
	retry    time.Duration
}

func (s *dnsService) start(ctx context.Context, source dnsSource) {
	s.ctx, s.cancel = context.WithCancel(ctx)
	s.done = make(chan struct{})

	initialized := make(chan struct{})
	go s.monitor(source, initialized)

	<-initialized
}

func (s *dnsService) monitor(source dnsSource, initialized chan struct{}) {
	defer close(s.done)

	changed := make(chan struct{}, 1)
	ended := make(chan struct{}, 1)
	active, healthy := false, false
	startWatch := func() {
		active = true

		go func() {
			_ = source.watch(s.ctx, func() {
				s.notifyRefresh(true)

				select {
				case changed <- struct{}{}:
				default:
				}
			})

			s.notifyRefresh(false)

			ended <- struct{}{}
		}()
	}
	startWatch()

	ticker := time.NewTicker(source.retry)
	defer ticker.Stop()

	ready := sync.OnceFunc(func() { close(initialized) })
	defer ready()

	diagnosticPending := false

	var (
		lastDiagnostic time.Time
		state          dnsSnapshot
	)

	for {
		refresh := true

		select {
		case <-s.ctx.Done():
			if active {
				<-ended
			}

			return
		case <-changed:
			healthy = true
		case <-ended:
			active, healthy = false, false
			// A final notification from a dead watcher cannot mark it healthy again.
			select {
			case <-changed:
			default:
			}
		case <-ticker.C:
			refresh = !healthy || state.ReadErr != nil
			if !refresh && !diagnosticPending {
				continue
			}

			if !active {
				startWatch()
			}
		}

		if s.ctx.Err() != nil {
			continue
		}

		changed := false
		if refresh {
			state, changed = s.refreshPending(source, healthy)
		}

		diagnosticPending = diagnosticPending || changed
		diagnosticPending, lastDiagnostic = s.reportTransition(state, diagnosticPending, lastDiagnostic)

		ready()
	}
}

var errDNSDiscovery = errors.New("DNS discovery unavailable")

func cloneDNSState(state dnsSnapshot) dnsSnapshot {
	state.Default = cloneDNSScope(state.Default)

	state.Split = slices.Clone(state.Split)
	for i := range state.Split {
		state.Split[i] = cloneDNSScope(state.Split[i])
	}

	state.Search = slices.Clone(state.Search)
	for i, domain := range state.Search {
		state.Search[i] = strings.ToLower(dns.Fqdn(domain))
	}

	slices.Sort(state.Search)
	state.Search = slices.Compact(state.Search)

	return state
}

func cloneDNSScope(scope dnsScope) dnsScope {
	scope.Servers = slices.Clone(scope.Servers)
	scope.Domains = slices.Clone(scope.Domains)

	return scope
}

func (s *dnsService) close() {
	s.gate.mu.Lock()
	s.closing = true
	s.gate.mu.Unlock()
	s.cancel()
	<-s.done
	s.exchanges.Wait()

	if s.public != nil {
		s.public.CloseIdleConnections()
	}
}

func (s *dnsService) refresh(source dnsSource, healthy bool) (dnsSnapshot, bool) {
	if healthy {
		state, err := source.read(s.ctx)
		if err == nil {
			return state, s.publish(state)
		}
	}
	// Drop scoped routes and grants before a potentially slow fallback read.
	changed := s.invalidateDiscovery()
	state := dnsSnapshot{}

	fallback, err := source.fallback(s.ctx)
	if err == nil {
		state.Default = fallback
	}

	state.ReadErr = errDNSDiscovery

	return state, s.publish(state) || changed
}

func (s *dnsService) invalidateDiscovery() bool {
	s.gate.mu.Lock()
	defer s.gate.mu.Unlock()

	if s.state.ReadErr != nil {
		return false
	}

	s.state = dnsSnapshot{}
	s.state.ReadErr = errDNSDiscovery
	s.epoch++
	clear(s.gate.grants)
	clear(s.gate.names)

	return true
}

func (s *dnsService) notifyRefresh(healthy bool) {
	s.gate.mu.Lock()
	defer s.gate.mu.Unlock()

	s.notified++
	s.watchHealthy = healthy
	s.gate.dnsPending = true
}

func (s *dnsService) refreshPending(source dnsSource, healthy bool) (dnsSnapshot, bool) {
	s.gate.mu.Lock()
	version := s.notified
	healthy = healthy && s.watchHealthy
	s.gate.mu.Unlock()
	state, changed := s.refresh(source, healthy)
	s.gate.mu.Lock()
	if version == s.notified {
		s.gate.dnsPending = false
	}
	s.gate.mu.Unlock()

	return state, changed
}

func (s *dnsService) reportTransition(state dnsSnapshot, pending bool, last time.Time) (bool, time.Time) {
	if !pending || s.diagnostic == nil || time.Since(last) < time.Second {
		return pending, last
	}

	message := "DNS routing snapshot refreshed"
	if state.ReadErr != nil {
		message = "DNS discovery unavailable; using current host DNS only"
	}

	s.diagnostic(message)

	return false, time.Now()
}
