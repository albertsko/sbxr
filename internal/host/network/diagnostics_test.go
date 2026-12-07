package network

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/albertsko/sbxr/internal/vm"
	"github.com/miekg/dns"
)

const (
	diagnosticSplitProbe = "split probe name"
	diagnosticCloudflare = "cloudflare"
	diagnosticPrivate    = "private.example"
)

func TestDNSDiagnosticsUseLiveState(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		split := dnsSnapshot{Split: []dnsScope{{Domains: []string{"Corp.Example"}}}, Search: []string{"lab.example"}}

		var (
			current atomic.Pointer[dnsSnapshot]
			broken  atomic.Bool
		)

		current.Store(&split)

		events := make(chan struct{}, 1)
		source := dnsSource{
			read: func(context.Context) (dnsSnapshot, error) {
				if broken.Load() {
					return dnsSnapshot{}, errors.New("read failed")
				}

				return *current.Load(), nil
			},
			fallback: func(context.Context) (dnsScope, error) { return dnsScope{}, nil },
			watch: func(ctx context.Context, changed func()) error {
				changed()

				for {
					select {
					case <-ctx.Done():
						return nil
					case <-events:
						changed()
					}
				}
			},
			retry: 20 * time.Millisecond,
		}

		config := vm.DNS{Mode: dnsTestAuto, PrivateDomains: []string{diagnosticPrivate}}
		service := &dnsService{gate: newGate("hostnames"), config: config}

		service.start(t.Context(), source)
		t.Cleanup(service.close)

		runtime := &Runtime{dns: service}
		awaitState := func(want DNSState) {
			t.Helper()

			synctest.Wait()

			if got := runtime.DNSState(); !reflect.DeepEqual(got, want) {
				t.Fatalf("DNS state = %+v, want %+v", got, want)
			}
		}
		refresh := func() { events <- struct{}{} }

		awaitState(DNSState{
			Mode: dnsTestAuto, PublicResolver: diagnosticCloudflare,
			SplitDomains: []string{dnsTestDomain + "."}, SearchDomains: []string{"lab.example."},
			PrivateDomains: []string{diagnosticPrivate},
		})

		snapshot := runtime.DNSState()
		snapshot.SplitDomains[0] = "mutated."
		snapshot.PrivateDomains[0] = "mutated."

		if got := runtime.DNSState(); got.SplitDomains[0] != dnsTestDomain+"." ||
			got.PrivateDomains[0] != diagnosticPrivate {
			t.Fatalf("caller mutation reached the service: %+v", got)
		}

		broken.Store(true)
		refresh()
		awaitState(DNSState{
			Mode: dnsTestAuto, PublicResolver: dnsTestHost, DiscoveryError: "discovery unavailable",
			SplitDomains: []string{}, SearchDomains: []string{}, PrivateDomains: []string{diagnosticPrivate},
		})

		current.Store(&dnsSnapshot{})
		broken.Store(false)
		time.Sleep(source.retry) // Advance the failed-discovery retry timer.
		awaitState(DNSState{
			Mode: dnsTestAuto, PublicResolver: diagnosticCloudflare,
			SplitDomains: []string{}, SearchDomains: []string{}, PrivateDomains: []string{diagnosticPrivate},
		})

		current.Store(&dnsSnapshot{VPNDefault: true})
		refresh()
		awaitState(DNSState{
			Mode: dnsTestAuto, PublicResolver: dnsTestHost, VPNDefault: true,
			SplitDomains: []string{}, SearchDomains: []string{}, PrivateDomains: []string{diagnosticPrivate},
		})

		service.gate.mu.Lock()
		service.gate.dnsPending = true
		service.gate.mu.Unlock()

		got := runtime.DNSState()
		if got.PublicResolver != "unavailable" || got.DiscoveryError == "" {
			t.Fatalf("pending refresh state = %+v", got)
		}
	})
}

func TestDoctorDoHFailure(t *testing.T) {
	t.Parallel()

	split := dnsSnapshot{
		Split: []dnsScope{
			{Domains: []string{dnsTestDomain}, Servers: []netip.AddrPort{netip.MustParseAddrPort("127.0.0.1:53")}},
		},
		Search: []string{"lab.example"},
	}

	for _, test := range []struct {
		name, mode, resolver string
		readErr, dohFails    bool
	}{
		{name: diagnosticSplitProbe, mode: dnsTestAuto, resolver: diagnosticCloudflare, dohFails: true},
		{name: "reachable", mode: dnsTestAuto, resolver: diagnosticCloudflare},
		{name: "unreachable", mode: dnsTestAuto, resolver: diagnosticCloudflare, dohFails: true},
		{name: "host mode", mode: dnsTestHost, resolver: dnsTestHost, dohFails: true},
		{name: "discovery failure", mode: dnsTestAuto, resolver: dnsTestHost, readErr: true, dohFails: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var (
				mu    sync.Mutex
				names []string
			)

			client, _ := dohFixture(t, func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)

				q := new(dns.Msg)
				if err := q.Unpack(body); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}

				mu.Lock()

				names = append(names, q.Question[0].Name)
				mu.Unlock()

				if test.dohFails {
					w.WriteHeader(http.StatusBadGateway)
					return
				}

				reply, _ := new(dns.Msg).SetReply(q).Pack()

				w.Header().Set("Content-Type", "application/dns-message")
				_, _ = w.Write(reply)
			})
			read := func(context.Context) (dnsSnapshot, error) {
				if test.readErr {
					return dnsSnapshot{}, errors.New("dynamic store closed")
				}

				snapshot := split
				if test.name == diagnosticSplitProbe {
					snapshot.Split = []dnsScope{{Domains: []string{dnsProbeName}}}
				}

				return snapshot, nil
			}

			config := vm.DNS{Mode: test.mode, PrivateDomains: []string{diagnosticPrivate}}

			state, err := probeDNS(t.Context(), config, read, client)
			if (err != nil) != test.dohFails {
				t.Fatalf("probe error = %v, want failure %t", err, test.dohFails)
			}

			if state.PublicResolver != test.resolver || state.Mode != test.mode {
				t.Fatalf("probe state = %+v", state)
			}

			wantSplit := []string{dnsTestDomain + "."}
			if test.name == diagnosticSplitProbe {
				wantSplit = []string{dnsProbeName}
			}

			if test.readErr {
				wantSplit = []string{}

				if !strings.Contains(state.DiscoveryError, "dynamic store closed") {
					t.Fatalf("discovery error = %q", state.DiscoveryError)
				}
			}

			if !slices.Equal(state.SplitDomains, wantSplit) {
				t.Fatalf("split domains = %q, want %q", state.SplitDomains, wantSplit)
			}

			mu.Lock()
			defer mu.Unlock()

			if !slices.Equal(names, []string{"example.com."}) {
				t.Fatalf("DoH queries = %q, want only the public probe", names)
			}

			data, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}

			if strings.Contains(string(data), "127.0.0.1") {
				t.Fatalf("diagnostics expose resolver addresses: %s", data)
			}
		})
	}
}

func TestDNSDiagnosticsDefaultIgnoresProbeName(t *testing.T) {
	t.Parallel()

	state := dnsSnapshot{Split: []dnsScope{{Domains: []string{dnsProbeName}}}}

	got := describeDNS(vm.DNS{Mode: dnsTestAuto}, state)
	if got.PublicResolver != diagnosticCloudflare {
		t.Fatalf("split probe domain changed default: %+v", got)
	}
}
