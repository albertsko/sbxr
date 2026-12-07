package network

import (
	"context"
	"fmt"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/vm"
	"github.com/miekg/dns"
)

func TestDNSNotificationBlocksStaleRoutes(t *testing.T) {
	t.Parallel()

	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprint("changed=", changed), func(t *testing.T) {
			t.Parallel()

			arrived, answerRelease := make(chan struct{}), make(chan struct{})

			releaseAnswer := sync.OnceFunc(func() { close(answerRelease) })
			defer releaseAnswer()

			reading, readRelease := make(chan struct{}), make(chan struct{})

			releaseRead := sync.OnceFunc(func() { close(readRelease) })
			defer releaseRead()

			events := make(chan struct{}, 1)

			var requests, reads atomic.Int32

			endpoint := hostDNSFixture(t, func(w dns.ResponseWriter, q *dns.Msg) {
				requests.Add(1)

				if q.Question[0].Name == "old.corp.example." {
					close(arrived)
					<-answerRelease
				}

				answer := new(dns.Msg).SetReply(q)
				rr, _ := dns.NewRR(q.Question[0].Name + " 60 IN A 192.0.2.7")
				answer.Answer = []dns.RR{rr}
				_ = w.WriteMsg(answer)
			})
			state := dnsSnapshot{Default: dnsScope{Servers: []netip.AddrPort{endpoint}}}
			service := &dnsService{
				gate:   newGate("hostnames", "old.corp.example", "seed.corp.example"),
				config: vm.DNS{Mode: dnsTestHost},
			}
			source := dnsSource{
				read: func(ctx context.Context) (dnsSnapshot, error) {
					if reads.Add(1) == 1 {
						return state, nil
					}

					close(reading)

					select {
					case <-readRelease:
					case <-ctx.Done():
					}

					if changed {
						return dnsSnapshot{}, nil
					}

					return state, nil
				},
				fallback: func(context.Context) (dnsScope, error) { return dnsScope{}, nil },
				watch: func(ctx context.Context, notify func()) error {
					notify()

					for {
						select {
						case <-ctx.Done():
							return nil
						case <-events:
							notify()
						}
					}
				},
				retry: time.Hour,
			}

			service.start(t.Context(), source)
			defer service.close()

			seed := new(dns.Msg).SetQuestion("seed.corp.example.", dns.TypeA)
			seed.Response = true
			rr, _ := dns.NewRR("seed.corp.example. 60 IN A 192.0.2.9")
			seed.Answer = []dns.RR{rr}
			service.gate.remember(seed, time.Now())

			done := make(chan *dns.Msg, 1)
			go func() { done <- resolveRefreshQuery(t, service, "old.corp.example.") }()

			awaitDNSRefresh(t, arrived)

			events <- struct{}{}

			awaitDNSRefresh(t, reading)
			releaseAnswer()

			var answer *dns.Msg
			select {
			case answer = <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("pending DNS answer did not finish")
			}

			if answer.Rcode != dns.RcodeServerFailure {
				t.Errorf("answer during pending refresh = %v", answer)
			}

			if service.gate.allows(netip.MustParseAddr("192.0.2.7"), time.Now()) {
				t.Error("old answer installed a grant during refresh")
			}

			if service.gate.allows(netip.MustParseAddr("192.0.2.9"), time.Now()) {
				t.Error("old grant remained usable during refresh")
			}

			wantNameGrant(t, service.gate, "old.corp.example", netip.MustParseAddr("192.0.2.7"), time.Now(), false)
			wantNameGrant(t, service.gate, "seed.corp.example", netip.MustParseAddr("192.0.2.9"), time.Now(), false)

			before := requests.Load()

			if answer := resolveRefreshQuery(t, service, "new.corp.example."); answer.Rcode != dns.RcodeServerFailure {
				t.Errorf("new query used pending route: %v", answer)
			}

			if requests.Load() != before {
				t.Error("new query reached stale upstream")
			}

			releaseRead()

			deadline := time.Now().Add(time.Second)

			for {
				service.gate.mu.Lock()
				pending := service.gate.dnsPending
				service.gate.mu.Unlock()

				if !pending {
					break
				}

				if time.Now().After(deadline) {
					t.Fatal("refresh did not finish")
				}

				time.Sleep(time.Millisecond)
			}

			wantNameGrant(t, service.gate, "seed.corp.example", netip.MustParseAddr("192.0.2.9"), time.Now(), !changed)
			wantNameGrant(t, service.gate, "old.corp.example", netip.MustParseAddr("192.0.2.7"), time.Now(), false)

			if allowed := service.gate.allows(netip.MustParseAddr("192.0.2.9"), time.Now()); allowed == changed {
				t.Errorf("preserved seed grant=%v, changed=%v", allowed, changed)
			}
		})
	}
}

func resolveRefreshQuery(t *testing.T, service *dnsService, name string) *dns.Msg {
	t.Helper()

	q := new(dns.Msg).SetQuestion(name, dns.TypeA)

	wire, err := q.Pack()
	if err != nil {
		t.Error(err)
		return new(dns.Msg)
	}

	answer := new(dns.Msg)

	if err := service.Resolve(
		t.Context(),
		DNSQuery{Transport: udpNetwork, Message: wire},
		func(data []byte) error { return answer.Unpack(data) },
	); err != nil {
		t.Error(err)
	}

	return answer
}

func TestDNSSearchOrderPreservesGrant(t *testing.T) {
	t.Parallel()

	service := &dnsService{gate: newGate("hostnames")}
	first := dnsSnapshot{Search: []string{dnsTestDomain, "branch.example"}}
	service.publish(first)

	answer := new(dns.Msg).SetQuestion("db.corp.example.", dns.TypeA)
	answer.Response = true
	rr, _ := dns.NewRR("db.corp.example. 60 IN A 192.0.2.7")
	answer.Answer = []dns.RR{rr}
	service.gate.remember(answer, time.Now())

	changed := service.publish(dnsSnapshot{Search: []string{"BRANCH.EXAMPLE.", dnsTestDomain, dnsTestDomain}})
	if changed || !service.gate.allows(netip.MustParseAddr("192.0.2.7"), time.Now()) {
		t.Fatal("equivalent search-domain set flushed grant")
	}
}

func TestDNSHealthyWatcherDoesNotPoll(t *testing.T) {
	t.Parallel()

	var reads atomic.Int32

	service := &dnsService{gate: newGate("hostnames")}
	source := dnsSource{
		read: func(context.Context) (dnsSnapshot, error) { reads.Add(1); return dnsSnapshot{}, nil },
		fallback: func(context.Context) (dnsScope, error) {
			t.Error("healthy discovery used fallback")
			return dnsScope{}, nil
		},
		watch: func(ctx context.Context, notify func()) error { notify(); <-ctx.Done(); return nil },
		retry: 10 * time.Millisecond,
	}
	service.start(t.Context(), source)
	time.Sleep(100 * time.Millisecond)
	service.close()

	if got := reads.Load(); got != 1 {
		t.Fatalf("healthy discovery reads=%d, want initial read only", got)
	}
}

func TestDNSQueuedNotificationStaysPending(t *testing.T) {
	t.Parallel()
	endpoint := hostDNSFixture(t, func(w dns.ResponseWriter, q *dns.Msg) { _ = w.WriteMsg(new(dns.Msg).SetReply(q)) })
	state := dnsSnapshot{Default: dnsScope{Servers: []netip.AddrPort{endpoint}}}
	events, notified := make(chan struct{}), make(chan struct{}, 2)
	reading, release := make(chan int, 2), make(chan struct{})

	var reads atomic.Int32

	service := &dnsService{gate: newGate("hostnames"), config: vm.DNS{Mode: dnsTestHost}}
	source := dnsSource{
		read: func(ctx context.Context) (dnsSnapshot, error) {
			count := reads.Add(1)
			if count == 1 {
				return state, nil
			}

			reading <- int(count)

			select {
			case <-release:
			case <-ctx.Done():
			}

			if count == 3 {
				return dnsSnapshot{}, nil
			}

			return state, nil
		},
		fallback: func(context.Context) (dnsScope, error) { return dnsScope{}, nil },
		watch: func(ctx context.Context, notify func()) error {
			notify()

			for {
				select {
				case <-ctx.Done():
					return nil
				case <-events:
					notify()

					notified <- struct{}{}
				}
			}
		},
		retry: time.Hour,
	}

	service.start(t.Context(), source)
	defer service.close()

	events <- struct{}{}

	awaitDNSRefresh(t, notified)

	if count := awaitDNSRefresh(t, reading); count != 2 {
		t.Fatalf("read=%d", count)
	}

	events <- struct{}{}

	awaitDNSRefresh(t, notified)

	select {
	case release <- struct{}{}:
	case <-time.After(2 * time.Second):
		t.Fatal("DNS read did not accept release")
	}

	if count := awaitDNSRefresh(t, reading); count != 3 {
		t.Fatalf("read=%d", count)
	}

	if answer := resolveRefreshQuery(t, service, "queued.corp.example."); answer.Rcode != dns.RcodeServerFailure {
		t.Fatalf("older refresh cleared newer notification: %v", answer)
	}

	close(release)
}

func TestDNSWatchLossPrecedesQueuedRefresh(t *testing.T) {
	t.Parallel()

	state := dnsSnapshot{Default: dnsScope{Servers: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.53:53")}}}
	service := &dnsService{gate: newGate("hostnames"), ctx: t.Context()}
	service.publish(state)

	source := dnsSource{
		read: func(context.Context) (dnsSnapshot, error) {
			t.Error("queued event trusted a lost watcher")
			return state, nil
		},
		fallback: func(context.Context) (dnsScope, error) { return dnsScope{}, nil },
	}

	service.notifyRefresh(false)
	// The queued change can be selected before the watcher-ended channel.
	refreshed, _ := service.refreshPending(source, true)
	if refreshed.ReadErr == nil || len(refreshed.Default.Servers) != 0 {
		t.Fatal("queued event restored scoped routing after watcher loss")
	}
}

func awaitDNSRefresh[T any](t *testing.T, event <-chan T) T {
	t.Helper()

	select {
	case value := <-event:
		return value
	case <-time.After(2 * time.Second):
		t.Fatal("DNS refresh event did not arrive")
	}

	var zero T

	return zero
}
