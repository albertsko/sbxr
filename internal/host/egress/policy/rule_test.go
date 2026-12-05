package policy

import (
	"strings"
	"testing"
)

const (
	testExampleDomain = "example.com"
	testIPv4          = "192.0.2.1"
	testGoodName      = "good.example"
	testBlockedName   = "blocked.example"
	testOtherName     = "other.example"
	testBothName      = "both.example"
	testInvalidName   = "bad..example"
	testBName         = "b.example"
	testWildcardGood  = "*.good.example"
	testAddrPort      = "192.0.2.1:443"
	testIPv4Prefix    = "192.0.2.0/24"
	testDeniedIPv4    = "192.0.2.10"
	testWWWName       = "www.example.com"
)

func TestNormalizeName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "lowercase and trailing root", input: "WWW.Example.COM.", want: testWWWName},
		{name: "unicode", input: "BÜCHER.Example", want: "xn--bcher-kva.example"},
		{name: "unicode separator", input: "www\u3002example.com", want: testWWWName},
		{
			name: "maximum length",
			input: strings.Repeat(
				"a",
				63,
			) + "." + strings.Repeat(
				"b",
				63,
			) + "." + strings.Repeat(
				"c",
				63,
			) + "." + strings.Repeat(
				"d",
				61,
			),
			want: strings.Repeat(
				"a",
				63,
			) + "." + strings.Repeat(
				"b",
				63,
			) + "." + strings.Repeat(
				"c",
				63,
			) + "." + strings.Repeat(
				"d",
				61,
			),
		},
		{name: "empty", input: "", wantErr: true},
		{name: "root", input: ".", wantErr: true},
		{name: "two trailing dots", input: "example.com..", wantErr: true},
		{name: "empty label", input: "example..com", wantErr: true},
		{name: "leading hyphen", input: "-example.com", wantErr: true},
		{name: "trailing hyphen", input: "example-.com", wantErr: true},
		{name: "underscore", input: "_service.example.com", wantErr: true},
		{name: "invalid UTF-8", input: "\xff.example", wantErr: true},
		{name: "long label", input: strings.Repeat("a", 64) + ".example", wantErr: true},
		{
			name: "long name",
			input: strings.Repeat(
				"a",
				63,
			) + "." + strings.Repeat(
				"b",
				63,
			) + "." + strings.Repeat(
				"c",
				63,
			) + "." + strings.Repeat(
				"d",
				63,
			),
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := NormalizeName(tt.input)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("NormalizeName(%q) = %q, want an error", tt.input, got)
				}

				return
			}

			if err != nil {
				t.Fatalf("NormalizeName(%q): %v", tt.input, err)
			}

			if got != tt.want {
				t.Errorf("NormalizeName(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestParseRule(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "exact domain", input: "Example.COM.", want: testExampleDomain},
		{name: "wildcard domain", input: "*.BÜCHER.Example.", want: "*.xn--bcher-kva.example"},
		{name: "IPv4 address", input: testIPv4, want: testIPv4},
		{name: "IPv6 address", input: "2001:0db8::1", want: "2001:db8::1"},
		{name: "mapped address", input: "::ffff:192.0.2.1", want: testIPv4},
		{name: "masked prefix", input: "192.0.2.129/24", want: testIPv4Prefix},
		{name: "mapped prefix", input: "::ffff:192.0.2.0/120", want: testIPv4Prefix},
		{name: "outer whitespace", input: " example.com ", want: testExampleDomain},
		{name: "empty", input: "", wantErr: true},
		{name: "bare wildcard", input: "*", wantErr: true},
		{name: "wildcard apex missing", input: "*.", wantErr: true},
		{name: "wildcard in label", input: "www.*.example", wantErr: true},
		{name: "invalid prefix", input: "192.0.2.1/33", wantErr: true},
		{name: "mapped broad prefix", input: "::ffff:0:0/95", wantErr: true},
		{name: "zone", input: "fe80::1%en0", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := ParseRule(tt.input)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ParseRule(%q) = %q, want an error", tt.input, got.String())
				}

				return
			}

			if err != nil {
				t.Fatalf("ParseRule(%q): %v", tt.input, err)
			}

			if got.String() != tt.want {
				t.Errorf("ParseRule(%q).String() = %q, want %q", tt.input, got.String(), tt.want)
			}

			roundTrip, err := ParseRule(got.String())
			if err != nil {
				t.Fatalf("ParseRule(%q) round trip: %v", got.String(), err)
			}

			if roundTrip.String() != got.String() {
				t.Errorf("rule round trip = %q, want %q", roundTrip.String(), got.String())
			}
		})
	}
}

func TestWildcardDoesNotMatchApex(t *testing.T) {
	t.Parallel()

	rule, err := ParseRule("*.example.com")
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		want bool
	}{
		{name: testExampleDomain, want: false},
		{name: testWWWName, want: true},
		{name: "deep.www.example.com", want: true},
		{name: "notexample.com", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := rule.matchesName(tt.name); got != tt.want {
				t.Errorf("matchesName(%q) = %t, want %t", tt.name, got, tt.want)
			}
		})
	}
}

func FuzzParseRule(f *testing.F) {
	for _, seed := range []string{
		testExampleDomain,
		"*.Example.COM.",
		testIPv4,
		testIPv4Prefix,
		"::ffff:192.0.2.1",
		"bücher.example",
		"",
		"\xff",
	} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, input string) {
		rule, err := ParseRule(input)
		if err != nil {
			return
		}

		if rule.String() == "" {
			t.Fatal("successful ParseRule returned an empty rule")
		}

		roundTrip, err := ParseRule(rule.String())
		if err != nil {
			t.Fatalf("ParseRule(%q) round trip: %v", rule.String(), err)
		}

		if roundTrip.String() != rule.String() {
			t.Errorf("round trip = %q, want %q", roundTrip.String(), rule.String())
		}
	})
}

func FuzzNormalizeName(f *testing.F) {
	for _, seed := range []string{
		testExampleDomain,
		"EXAMPLE.COM.",
		"bücher.example",
		"a..b",
		"",
		"\xff",
	} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, input string) {
		got, err := NormalizeName(input)
		if err != nil {
			return
		}

		if got == "" || len(got) > maxNameLength {
			t.Fatalf("NormalizeName(%q) returned invalid length %d", input, len(got))
		}

		if got != strings.ToLower(got) {
			t.Errorf("NormalizeName(%q) = %q, want lowercase", input, got)
		}

		if strings.HasSuffix(got, ".") {
			t.Errorf("NormalizeName(%q) = %q, want no trailing dot", input, got)
		}

		again, err := NormalizeName(got)
		if err != nil {
			t.Fatalf("NormalizeName(%q) is not idempotent: %v", got, err)
		}

		if again != got {
			t.Errorf("NormalizeName(%q) = %q on second pass", got, again)
		}
	})
}
