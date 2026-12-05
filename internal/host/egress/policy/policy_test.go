package policy

import (
	"net/netip"
	"testing"
)

func TestFlowPrecedenceMatrix(t *testing.T) {
	t.Parallel()

	const generation = 42

	tests := []struct {
		name       string
		proto      Proto
		dst        string
		names      []string
		allow      []string
		deny       []string
		fixed      bool
		source     string
		want       Verdict
		wantReason Reason
		wantRule   string
	}{
		// Fixed deny, deny rules, allow rules, then deny by default.
		{
			name:       "fixed beats every matching rule",
			proto:      ProtoTCP,
			dst:        testAddrPort,
			names:      []string{testGoodName},
			allow:      []string{testGoodName, testIPv4},
			deny:       []string{testGoodName, testIPv4},
			fixed:      true,
			want:       VerdictDeny,
			wantReason: ReasonFixedDeny,
		},
		{
			name:       "domain deny beats IP allow",
			proto:      ProtoTCP,
			dst:        testAddrPort,
			names:      []string{testBlockedName},
			allow:      []string{testIPv4Prefix},
			deny:       []string{testBlockedName},
			want:       VerdictDeny,
			wantReason: ReasonDenyRule,
			wantRule:   testBlockedName,
		},
		{
			name:       "IP deny beats domain allow",
			proto:      ProtoTCP,
			dst:        testAddrPort,
			names:      []string{testGoodName},
			allow:      []string{testGoodName},
			deny:       []string{testIPv4Prefix},
			want:       VerdictDeny,
			wantReason: ReasonDenyRule,
			wantRule:   testIPv4Prefix,
		},
		{
			name:       "domain deny beats same domain allow",
			proto:      ProtoTCP,
			dst:        testAddrPort,
			names:      []string{testBothName},
			allow:      []string{testBothName},
			deny:       []string{testBothName},
			want:       VerdictDeny,
			wantReason: ReasonDenyRule,
			wantRule:   testBothName,
		},
		{
			name:       "IP deny beats same IP allow",
			proto:      ProtoTCP,
			dst:        testAddrPort,
			names:      []string{testOtherName},
			allow:      []string{testIPv4},
			deny:       []string{testIPv4},
			want:       VerdictDeny,
			wantReason: ReasonDenyRule,
			wantRule:   testIPv4,
		},
		{
			name:       "domain allow",
			proto:      ProtoTCP,
			dst:        testAddrPort,
			names:      []string{testGoodName},
			allow:      []string{testGoodName},
			want:       VerdictAllow,
			wantReason: ReasonAllowRule,
			wantRule:   testGoodName,
		},
		{
			name:       "wildcard domain allow",
			proto:      ProtoTCP,
			dst:        testAddrPort,
			names:      []string{"deep.good.example"},
			allow:      []string{testWildcardGood},
			want:       VerdictAllow,
			wantReason: ReasonAllowRule,
			wantRule:   testWildcardGood,
		},
		{
			name:       "wildcard excludes apex",
			proto:      ProtoTCP,
			dst:        testAddrPort,
			names:      []string{testGoodName},
			allow:      []string{testWildcardGood},
			want:       VerdictDeny,
			wantReason: ReasonDefaultDeny,
		},
		{
			name:       "IP allow needs no name",
			proto:      ProtoTCP,
			dst:        testAddrPort,
			allow:      []string{testIPv4Prefix},
			want:       VerdictAllow,
			wantReason: ReasonAllowRule,
			wantRule:   testIPv4Prefix,
		},
		{
			name:       "default deny for verified name",
			proto:      ProtoTCP,
			dst:        testAddrPort,
			names:      []string{testOtherName},
			want:       VerdictDeny,
			wantReason: ReasonDefaultDeny,
		},

		// Only verified, unambiguous names can authorize a TCP flow.
		{
			name:       "domain allow does not match nameless flow",
			proto:      ProtoTCP,
			dst:        testAddrPort,
			allow:      []string{testGoodName},
			want:       VerdictDeny,
			wantReason: ReasonDefaultDeny,
		},
		{
			name:       "visible unbound name is unclassified",
			proto:      ProtoTCP,
			dst:        testAddrPort,
			source:     "sni",
			allow:      []string{testGoodName},
			want:       VerdictDeny,
			wantReason: ReasonUnclassified,
		},
		{
			name:       "invalid verified name is unclassified",
			proto:      ProtoTCP,
			dst:        testAddrPort,
			names:      []string{testInvalidName},
			allow:      []string{"192.0.2.2"},
			want:       VerdictDeny,
			wantReason: ReasonUnclassified,
		},
		{
			name:       "different bound-name verdicts are unclassified",
			proto:      ProtoTCP,
			dst:        testAddrPort,
			names:      []string{testGoodName, testOtherName},
			allow:      []string{testGoodName},
			want:       VerdictDeny,
			wantReason: ReasonUnclassified,
		},
		{
			name:       "IP allow can authorize ambiguous names",
			proto:      ProtoTCP,
			dst:        testAddrPort,
			names:      []string{testGoodName, testOtherName},
			allow:      []string{testGoodName, testIPv4},
			want:       VerdictAllow,
			wantReason: ReasonAllowRule,
			wantRule:   testIPv4,
		},
		{
			name:       "IP deny blocks ambiguous names",
			proto:      ProtoTCP,
			dst:        testAddrPort,
			names:      []string{testGoodName, testOtherName},
			allow:      []string{testGoodName},
			deny:       []string{testIPv4},
			want:       VerdictDeny,
			wantReason: ReasonDenyRule,
			wantRule:   testIPv4,
		},
		{
			name:       "domain deny blocks an ambiguous allow",
			proto:      ProtoTCP,
			dst:        testAddrPort,
			names:      []string{testGoodName, testBlockedName},
			allow:      []string{testGoodName},
			deny:       []string{testBlockedName},
			want:       VerdictDeny,
			wantReason: ReasonDenyRule,
			wantRule:   testBlockedName,
		},
		{
			name:       "different names with allow verdict agree",
			proto:      ProtoTCP,
			dst:        testAddrPort,
			names:      []string{"a.example", testBName},
			allow:      []string{testBName, "a.example"},
			want:       VerdictAllow,
			wantReason: ReasonAllowRule,
			wantRule:   testBName,
		},

		// UDP domain allows never authorize, but every matching deny still wins.
		{
			name:       "UDP IP deny beats IP allow",
			proto:      ProtoUDP,
			dst:        testAddrPort,
			names:      []string{testGoodName},
			allow:      []string{testIPv4},
			deny:       []string{testIPv4Prefix},
			want:       VerdictDeny,
			wantReason: ReasonDenyRule,
			wantRule:   testIPv4Prefix,
		},
		{
			name:       "UDP exact domain deny beats CIDR allow",
			proto:      ProtoUDP,
			dst:        testAddrPort,
			names:      []string{testBlockedName},
			allow:      []string{testIPv4Prefix},
			deny:       []string{testBlockedName},
			want:       VerdictDeny,
			wantReason: ReasonDenyRule,
			wantRule:   testBlockedName,
		},
		{
			name:       "UDP wildcard domain deny beats CIDR allow",
			proto:      ProtoUDP,
			dst:        testAddrPort,
			names:      []string{"deep.blocked.example"},
			allow:      []string{testIPv4Prefix},
			deny:       []string{"*.blocked.example"},
			want:       VerdictDeny,
			wantReason: ReasonDenyRule,
			wantRule:   "*.blocked.example",
		},
		{
			name:       "UDP denied name among bindings beats CIDR allow",
			proto:      ProtoUDP,
			dst:        testAddrPort,
			names:      []string{testGoodName, testBlockedName},
			allow:      []string{testIPv4Prefix},
			deny:       []string{testBlockedName},
			want:       VerdictDeny,
			wantReason: ReasonDenyRule,
			wantRule:   testBlockedName,
		},
		{
			name:       "UDP domain allow alone suggests TCP",
			proto:      ProtoUDP,
			dst:        testAddrPort,
			names:      []string{testGoodName},
			allow:      []string{testGoodName},
			want:       VerdictDeny,
			wantReason: ReasonUDPDomainOnly,
		},
		{
			name:       "UDP ambiguous names remain unclassified",
			proto:      ProtoUDP,
			dst:        testAddrPort,
			names:      []string{testGoodName, testOtherName},
			allow:      []string{testGoodName},
			want:       VerdictDeny,
			wantReason: ReasonUnclassified,
		},
		{
			name:       "UDP without a name defaults deny",
			proto:      ProtoUDP,
			dst:        testAddrPort,
			want:       VerdictDeny,
			wantReason: ReasonDefaultDeny,
		},
		{
			name:       "UDP verified unmatched name defaults deny",
			proto:      ProtoUDP,
			dst:        testAddrPort,
			names:      []string{testOtherName},
			want:       VerdictDeny,
			wantReason: ReasonDefaultDeny,
		},

		// Address normalization closes IPv4-mapped IPv6 bypasses.
		{
			name:       "mapped destination matches IPv4 deny",
			proto:      ProtoTCP,
			dst:        "[::ffff:192.0.2.1]:443",
			names:      []string{testGoodName},
			allow:      []string{testGoodName},
			deny:       []string{testIPv4Prefix},
			want:       VerdictDeny,
			wantReason: ReasonDenyRule,
			wantRule:   testIPv4Prefix,
		},
		{
			name:       "unknown protocol honors IP deny",
			proto:      Proto(200),
			dst:        testAddrPort,
			deny:       []string{testIPv4},
			want:       VerdictDeny,
			wantReason: ReasonDenyRule,
			wantRule:   testIPv4,
		},
		{
			name:       "unknown protocol honors domain deny",
			proto:      Proto(200),
			dst:        testAddrPort,
			names:      []string{testBlockedName},
			allow:      []string{testIPv4Prefix},
			deny:       []string{testBlockedName},
			want:       VerdictDeny,
			wantReason: ReasonDenyRule,
			wantRule:   testBlockedName,
		},
		{
			name:       "unknown protocol cannot use IP allow",
			proto:      Proto(200),
			dst:        testAddrPort,
			allow:      []string{testIPv4},
			want:       VerdictDeny,
			wantReason: ReasonUnclassified,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dst := netip.MustParseAddrPort(tt.dst)

			compiled, err := Compile(Options{
				Allow: tt.allow,
				Deny:  tt.deny,
				FixedDeny: func(got netip.AddrPort) bool {
					if tt.fixed && got.Addr().Is4In6() {
						t.Errorf("FixedDeny received mapped address %s", got)
					}

					return tt.fixed
				},
				Generation: generation,
			})
			if err != nil {
				t.Fatal(err)
			}

			source := tt.source
			if source == "" && len(tt.names) != 0 {
				source = "dns"
			}

			got := compiled.Flow(Flow{
				Proto:      tt.proto,
				Dst:        dst,
				Names:      tt.names,
				NameSource: source,
			})

			want := Decision{Verdict: tt.want, Reason: tt.wantReason, Rule: tt.wantRule, Generation: generation}
			if got != want {
				t.Errorf("Flow() = %+v, want %+v", got, want)
			}
		})
	}
}

func TestNameDecisionMatrix(t *testing.T) {
	t.Parallel()

	compiled := mustCompile(t, Options{
		Allow:      []string{"*.example.com", testBothName},
		Deny:       []string{testBlockedName, testBothName},
		Generation: 7,
	})

	tests := []struct {
		name       string
		input      string
		want       Verdict
		wantReason Reason
		wantRule   string
	}{
		{
			name:       "deny",
			input:      "BLOCKED.EXAMPLE.",
			want:       VerdictDeny,
			wantReason: ReasonDenyRule,
			wantRule:   testBlockedName,
		},
		{
			name:       "deny beats allow",
			input:      testBothName,
			want:       VerdictDeny,
			wantReason: ReasonDenyRule,
			wantRule:   testBothName,
		},
		{
			name:       "allow wildcard",
			input:      "deep.example.com",
			want:       VerdictAllow,
			wantReason: ReasonAllowRule,
			wantRule:   "*.example.com",
		},
		{name: "wildcard excludes apex", input: testExampleDomain, want: VerdictDeny, wantReason: ReasonDefaultDeny},
		{name: "invalid", input: testInvalidName, want: VerdictDeny, wantReason: ReasonDefaultDeny},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := compiled.Name(tt.input)

			want := Decision{Verdict: tt.want, Reason: tt.wantReason, Rule: tt.wantRule, Generation: 7}
			if got != want {
				t.Errorf("Name(%q) = %+v, want %+v", tt.input, got, want)
			}
		})
	}
}

func TestAddrDecisionMatrix(t *testing.T) {
	t.Parallel()

	compiled := mustCompile(t, Options{
		Allow: []string{testIPv4Prefix},
		Deny:  []string{testDeniedIPv4},
		FixedDeny: func(dst netip.AddrPort) bool {
			return dst.Port() == 22
		},
		Generation: 8,
	})

	tests := []struct {
		name       string
		dst        string
		want       Verdict
		wantReason Reason
		wantRule   string
	}{
		{name: "fixed", dst: "192.0.2.20:22", want: VerdictDeny, wantReason: ReasonFixedDeny},
		{name: "deny", dst: "192.0.2.10:443", want: VerdictDeny, wantReason: ReasonDenyRule, wantRule: testDeniedIPv4},
		{
			name:       "mapped deny",
			dst:        "[::ffff:192.0.2.10]:443",
			want:       VerdictDeny,
			wantReason: ReasonDenyRule,
			wantRule:   testDeniedIPv4,
		},
		{
			name:       "allow",
			dst:        "192.0.2.20:443",
			want:       VerdictAllow,
			wantReason: ReasonAllowRule,
			wantRule:   testIPv4Prefix,
		},
		{name: "default", dst: "198.51.100.1:443", want: VerdictDeny, wantReason: ReasonDefaultDeny},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := compiled.Addr(netip.MustParseAddrPort(tt.dst))

			want := Decision{Verdict: tt.want, Reason: tt.wantReason, Rule: tt.wantRule, Generation: 8}
			if got != want {
				t.Errorf("Addr(%q) = %+v, want %+v", tt.dst, got, want)
			}
		})
	}
}

func TestClosed(t *testing.T) {
	t.Parallel()

	closed := Closed(99)

	want := Decision{Verdict: VerdictDeny, Reason: ReasonConfigClosed, Generation: 99}
	if got := closed.Name(testExampleDomain); got != want {
		t.Errorf("Name() = %+v, want %+v", got, want)
	}

	if got := closed.Addr(netip.MustParseAddrPort(testAddrPort)); got != want {
		t.Errorf("Addr() = %+v, want %+v", got, want)
	}

	if got := closed.Flow(Flow{Proto: ProtoTCP, Dst: netip.MustParseAddrPort(testAddrPort)}); got != want {
		t.Errorf("Flow() = %+v, want %+v", got, want)
	}
}

func TestCompileRejectsInvalidRule(t *testing.T) {
	t.Parallel()

	if _, err := Compile(Options{Allow: []string{testGoodName, testInvalidName}}); err == nil {
		t.Fatal("Compile() succeeded with an invalid allow rule")
	}

	if _, err := Compile(Options{Deny: []string{testInvalidName}}); err == nil {
		t.Fatal("Compile() succeeded with an invalid deny rule")
	}
}

func FuzzFlowDecision(f *testing.F) {
	f.Add(testGoodName, testBlockedName, testGoodName, testIPv4, uint8(ProtoTCP), false)
	f.Add(testIPv4Prefix, testIPv4, "", "::ffff:192.0.2.1", uint8(ProtoUDP), false)
	f.Add(testIPv4Prefix, testBlockedName, testBlockedName, testIPv4, uint8(ProtoUDP), false)
	f.Add(testIPv4Prefix, testBlockedName, testBlockedName, testIPv4, uint8(200), false)
	f.Add("", testIPv4Prefix, testInvalidName, testIPv4, uint8(ProtoTCP), true)

	f.Fuzz(func(t *testing.T, allowText, denyText, name, addrText string, protoValue uint8, fixed bool) {
		addr, err := netip.ParseAddr(addrText)
		if err != nil || addr.Zone() != "" {
			return
		}

		var allow []string
		if allowText != "" {
			allow = []string{allowText}
		}

		var (
			deny     []string
			denyRule Rule
		)
		if denyText != "" {
			denyRule, err = ParseRule(denyText)
			if err != nil {
				return
			}

			deny = []string{denyText}
		}

		compiled, err := Compile(Options{
			Allow: allow,
			Deny:  deny,
			FixedDeny: func(netip.AddrPort) bool {
				return fixed
			},
			Generation: 123,
		})
		if err != nil {
			return
		}

		var names []string
		if name != "" {
			names = []string{name}
		}

		flow := Flow{
			Proto: Proto(protoValue),
			Dst:   netip.AddrPortFrom(addr, 443),
			Names: names,
		}
		decision := compiled.Flow(flow)

		if fixed {
			if decision.Verdict != VerdictDeny || decision.Reason != ReasonFixedDeny {
				t.Fatalf("fixed deny lost: %+v", decision)
			}

			return
		}

		denyMatches := denyText != "" && denyRule.matchesAddr(addr)

		if denyText != "" && name != "" {
			normalized, normalizeErr := NormalizeName(name)
			denyMatches = denyMatches || normalizeErr == nil && denyRule.matchesName(normalized)
		}

		if denyMatches {
			if decision.Verdict != VerdictDeny || decision.Reason != ReasonDenyRule {
				t.Fatalf("matching deny rule %q lost: %+v", denyRule.String(), decision)
			}
		}

		if !decision.Verdict.IsAVerdict() || !decision.Reason.IsAReason() {
			t.Fatalf("Flow() returned invalid enums: %+v", decision)
		}

		if decision.Generation != 123 {
			t.Errorf("Flow() generation = %d, want 123", decision.Generation)
		}

		if decision.Rule != "" {
			if _, err := ParseRule(decision.Rule); err != nil {
				t.Errorf("Flow() returned invalid rule %q: %v", decision.Rule, err)
			}
		}
	})
}

func mustCompile(t *testing.T, opts Options) *Policy {
	t.Helper()

	compiled, err := Compile(opts)
	if err != nil {
		t.Fatal(err)
	}

	return compiled
}
