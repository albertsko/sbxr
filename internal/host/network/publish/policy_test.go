package publish_test

import (
	"testing"

	"github.com/albertsko/sbxr/internal/host/network/publish"
)

func TestParsePortRange(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		text      string
		wantFirst uint16
		wantLast  uint16
		wantError bool
	}{
		{name: "single", text: "443", wantFirst: 443, wantLast: 443},
		{name: "range", text: "1024-65535", wantFirst: 1024, wantLast: 65535},
		{name: "outer whitespace", text: " 8080 ", wantFirst: 8080, wantLast: 8080},
		{name: "empty", text: "", wantError: true},
		{name: "zero", text: "0", wantError: true},
		{name: "too large", text: "65536", wantError: true},
		{name: "descending", text: "9000-8000", wantError: true},
		{name: "inner whitespace", text: "80 - 81", wantError: true},
		{name: "extra dash", text: "1-2-3", wantError: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := publish.ParsePortRange(tt.text)
			if tt.wantError {
				if err == nil {
					t.Fatalf("ParsePortRange(%q) succeeded", tt.text)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			if got.First() != tt.wantFirst || got.Last() != tt.wantLast {
				t.Fatalf(
					"ParsePortRange(%q) = %d-%d, want %d-%d",
					tt.text,
					got.First(),
					got.Last(),
					tt.wantFirst,
					tt.wantLast,
				)
			}
		})
	}
}

func TestPolicyDenyPrecedesAllow(t *testing.T) {
	t.Parallel()

	allow := mustRange(t, 1000, 2000)
	deny := mustRange(t, 1500, 1600)
	policy := publish.NewPolicy([]publish.PortRange{allow}, []publish.PortRange{deny})

	for _, port := range []uint16{1000, 1499, 1601, 2000} {
		if !policy.Allows(port) {
			t.Errorf("Policy.Allows(%d) = false, want true", port)
		}
	}

	for _, port := range []uint16{0, 999, 1500, 1550, 1600, 2001} {
		if policy.Allows(port) {
			t.Errorf("Policy.Allows(%d) = true, want false", port)
		}
	}
}

func TestPolicyDefault(t *testing.T) {
	t.Parallel()

	policy := publish.NewPolicy(nil, nil)
	if policy.Allows(1023) {
		t.Fatal("default policy allowed privileged port 1023")
	}

	if !policy.Allows(1024) || !policy.Allows(65535) {
		t.Fatal("default policy did not allow 1024-65535")
	}

	denyAll := publish.NewPolicy([]publish.PortRange{}, nil)
	if denyAll.Allows(8080) {
		t.Fatal("explicit empty allow policy allowed port 8080")
	}
}

func FuzzParsePortRange(f *testing.F) {
	for _, seed := range []string{"80", "1024-65535", "0", "", "1-2-3", " 8080 "} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, text string) {
		portRange, err := publish.ParsePortRange(text)
		if err != nil {
			return
		}

		if portRange.First() == 0 || portRange.First() > portRange.Last() {
			t.Fatalf("ParsePortRange(%q) returned invalid range %s", text, portRange)
		}

		roundTrip, err := publish.ParsePortRange(portRange.String())
		if err != nil {
			t.Fatalf("parse normalized range %q: %v", portRange, err)
		}

		if roundTrip != portRange {
			t.Fatalf("round trip = %v, want %v", roundTrip, portRange)
		}
	})
}

func FuzzPolicyDenyPrecedence(f *testing.F) {
	f.Add(uint16(1500), uint16(1000), uint16(2000), uint16(1400), uint16(1600))
	f.Add(uint16(80), uint16(1), uint16(1023), uint16(443), uint16(443))
	f.Add(uint16(0), uint16(1), uint16(65535), uint16(1), uint16(1))

	f.Fuzz(func(t *testing.T, port, allowFirst, allowLast, denyFirst, denyLast uint16) {
		allowFirst, allowLast = normalizeFuzzRange(allowFirst, allowLast)
		denyFirst, denyLast = normalizeFuzzRange(denyFirst, denyLast)

		allow := mustRange(t, allowFirst, allowLast)
		deny := mustRange(t, denyFirst, denyLast)
		policy := publish.NewPolicy([]publish.PortRange{allow}, []publish.PortRange{deny})

		want := port >= allowFirst && port <= allowLast &&
			(port < denyFirst || port > denyLast)
		if got := policy.Allows(port); got != want {
			t.Fatalf(
				"Policy.Allows(%d) = %t, want %t for allow %s and deny %s",
				port,
				got,
				want,
				allow,
				deny,
			)
		}
	})
}

func normalizeFuzzRange(first, last uint16) (uint16, uint16) {
	if first == 0 {
		first = 1
	}

	if last == 0 {
		last = 1
	}

	if first > last {
		first, last = last, first
	}

	return first, last
}

func mustRange(t *testing.T, first, last uint16) publish.PortRange {
	t.Helper()

	portRange, err := publish.NewPortRange(first, last)
	if err != nil {
		t.Fatal(err)
	}

	return portRange
}
