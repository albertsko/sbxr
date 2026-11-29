package daemon

import (
	"log/slog"
	"net/netip"
	"testing"

	"github.com/albertsko/sbxr/internal/host/audit"
	"github.com/albertsko/sbxr/internal/host/egress/policy"
	"github.com/albertsko/sbxr/internal/host/network/flows"
	networkstack "github.com/albertsko/sbxr/internal/host/network/stack"
	"github.com/albertsko/sbxr/internal/local/config"
)

func TestCompiledHostPolicyUsesEffectiveRulesAndFixedDenies(t *testing.T) {
	t.Parallel()

	daemon := &Daemon{
		loopback:       []netip.Addr{netip.MustParseAddr("127.0.0.2")},
		localAddresses: []netip.Addr{netip.MustParseAddr("192.0.2.1")},
		hosts:          make(map[string]*host),
	}
	effective := effectiveEgress(
		[]string{"0.0.0.0/0", "::/0", "allowed.test"},
		[]string{"192.0.2.64/26"},
	)

	compiled, err := compileHostPolicy(effective, 7, daemon.fixedDeny)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name   string
		flow   policy.Flow
		reason policy.Reason
	}{
		{
			name: "IP allow",
			flow: policy.Flow{
				Proto: policy.ProtoTCP,
				Dst:   netip.MustParseAddrPort("192.0.2.1:443"),
			},
			reason: policy.ReasonAllowRule,
		},
		{
			name: "deny wins",
			flow: policy.Flow{
				Proto: policy.ProtoTCP,
				Dst:   netip.MustParseAddrPort("192.0.2.100:443"),
			},
			reason: policy.ReasonDenyRule,
		},
		{
			name: "domain allow",
			flow: policy.Flow{
				Proto: policy.ProtoTCP,
				Dst:   netip.MustParseAddrPort("198.51.100.10:443"),
				Names: []string{"allowed.test"},
			},
			reason: policy.ReasonAllowRule,
		},
		{
			name: "loopback",
			flow: policy.Flow{
				Proto: policy.ProtoTCP,
				Dst:   netip.MustParseAddrPort("127.0.0.42:443"),
			},
			reason: policy.ReasonFixedDeny,
		},
		{
			name: "gateway",
			flow: policy.Flow{
				Proto: policy.ProtoTCP,
				Dst: netip.AddrPortFrom(
					networkstack.GatewayIPv4,
					443,
				),
			},
			reason: policy.ReasonFixedDeny,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			decision := compiled.Flow(test.flow)
			if decision.Reason != test.reason || decision.Generation != 7 {
				t.Errorf("decision = %+v, want reason %s generation 7", decision, test.reason)
			}
		})
	}
}

func TestDNSUpstreamOverrideIsReturnedWithoutSystemFallback(t *testing.T) {
	t.Parallel()

	upstreams := newDNSUpstreams()
	want := []netip.AddrPort{
		netip.MustParseAddrPort("192.0.2.53:5353"),
		netip.MustParseAddrPort("[2001:db8::53]:53"),
	}
	upstreams.SetOverride(want, true)

	got, err := upstreams.Servers(t.Context(), "example.test")
	if err != nil {
		t.Fatal(err)
	}

	if len(got) != len(want) {
		t.Fatalf("servers = %v, want %v", got, want)
	}

	for index := range want {
		if got[index] != want[index] {
			t.Errorf("servers[%d] = %s, want %s", index, got[index], want[index])
		}
	}
}

func TestAuditMappingAlwaysSetsNameSource(t *testing.T) {
	t.Parallel()

	log, err := audit.Open(t.TempDir(), audit.Options{})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := log.Close(); err != nil {
			t.Errorf("close audit log: %v", err)
		}
	})

	daemon := &Daemon{
		logger: slog.New(slog.DiscardHandler),
		audit:  log,
	}
	actor := &host{daemon: daemon, name: "dev"}

	actor.auditFlow(flows.Event{
		Proto:      auditProtoTCP,
		Dst:        netip.MustParseAddrPort("192.0.2.80:443"),
		Name:       "",
		NameSource: "",
		Decision: policy.Decision{
			Verdict:    policy.VerdictDeny,
			Reason:     policy.ReasonDefaultDeny,
			Rule:       "",
			Generation: 9,
		},
	})
	actor.auditDNS(
		newPolicyState(policy.Closed(10)),
		"blocked.test",
		1,
		policy.ReasonConfigClosed.String(),
		"",
	)

	events, _, err := log.Query(t.Context(), audit.Filter{Verdict: "deny"}, 0, 10)
	if err != nil {
		t.Fatal(err)
	}

	if len(events) != 2 ||
		events[0].NameSource != "none" ||
		events[1].NameSource != auditKindDNS ||
		events[1].Generation != 10 {
		t.Fatalf("audit events = %+v, want explicit flow and DNS name sources", events)
	}
}

func effectiveEgress(allow, deny []string) config.EffectiveHost {
	result := config.EffectiveHost{}
	for _, rule := range allow {
		result.Egress.Allow = append(result.Egress.Allow, config.Attributed[config.EgressRule]{
			Value: config.EgressRule(rule),
		})
	}

	for _, rule := range deny {
		result.Egress.Deny = append(result.Egress.Deny, config.Attributed[config.EgressRule]{
			Value: config.EgressRule(rule),
		})
	}

	return result
}
