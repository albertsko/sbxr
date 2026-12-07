package network

import (
	"context"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/miekg/dns"
)

func TestLinuxDNSFailedSamplesPreserveFallback(t *testing.T) {
	t.Parallel()
	source, server := resolvedFixture(t)

	var recovered atomic.Bool

	samples := make(chan struct{}, 16)

	if err := server.ExportMethodTable(map[string]any{
		resolvedGetAllMethod: func(_ string) (map[string]dbus.Variant, *dbus.Error) {
			samples <- struct{}{}

			if !recovered.Load() {
				return nil, dbus.NewError("org.freedesktop.DBus.Error.Failed", []any{"discovery failed"})
			}

			return map[string]dbus.Variant{
				resolvedDomainsProperty: dbus.MakeVariant([]resolvedDomain{}),
				resolvedDNSProperty:     dbus.MakeVariant([]resolvedDNS{}),
			}, nil
		},
	}, resolvedPath, "org.freedesktop.DBus.Properties"); err != nil {
		t.Fatal(err)
	}

	endpoint := hostDNSFixture(t, func(w dns.ResponseWriter, q *dns.Msg) {
		answer := new(dns.Msg).SetReply(q)
		record, _ := dns.NewRR(q.Question[0].Name + " 60 IN A 192.0.2.7")
		answer.Answer = []dns.RR{record}
		_ = w.WriteMsg(answer)
	})
	service := &dnsService{gate: newGate("hostnames"), ctx: t.Context()}
	source.published = service.publishedSnapshot
	fallback := dnsSource{
		read:     source.read,
		fallback: func(context.Context) (dnsScope, error) { return dnsScope{Servers: []netip.AddrPort{endpoint}}, nil },
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	changed, done := make(chan struct{}, 16), make(chan error, 1)
	go func() {
		done <- source.watch(ctx, func() {
			service.notifyRefresh(true)

			changed <- struct{}{}
		})
	}()

	awaitLinuxDNSChange(t, changed, done)

	state, _ := service.refreshPending(fallback, true)
	if state.ReadErr == nil {
		t.Fatal("fixture did not publish discovery failure")
	}

	awaitDNSRefresh(t, samples)

	for range 2 {
		awaitDNSRefresh(t, samples)

		select {
		case <-changed:
			t.Error("failed sample invalidated published fallback")
		case err := <-done:
			t.Fatalf("watch stopped: %v", err)
		case <-time.After(150 * time.Millisecond):
		}

		answer := resolveRefreshQuery(t, service, "fallback.example.")
		if answer.Rcode != dns.RcodeSuccess || len(answer.Answer) != 1 {
			t.Fatalf("fallback unusable during repeated discovery failure: %v", answer)
		}
	}

	recovered.Store(true)
	awaitLinuxDNSChange(t, changed, done)

	state, _ = service.refreshPending(fallback, true)
	if state.ReadErr != nil {
		t.Fatal("successful sample did not restore discovery")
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
