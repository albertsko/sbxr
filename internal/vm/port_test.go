package vm

import "testing"

//nolint:goconst // Literal parser expectations are independent of implementation constants.
func TestPortOverrideCommit(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		spec      string
		want      Port
		canonical string
	}{
		{"8080:80", Port{"127.0.0.1", 8080, 80, "tcp"}, "127.0.0.1:8080:80/tcp"},
		{"127.0.0.2:5353:53/udp", Port{"127.0.0.2", 5353, 53, "udp"}, "127.0.0.2:5353:53/udp"},
		{"[::1]:8080:80", Port{"::1", 8080, 80, "tcp"}, "[::1]:8080:80/tcp"},
		{"65535:65535", Port{"127.0.0.1", 65535, 65535, "tcp"}, "127.0.0.1:65535:65535/tcp"},
	} {
		t.Run(test.spec, func(t *testing.T) {
			t.Parallel()

			got, err := ParsePort(test.spec)
			if err != nil || got != test.want {
				t.Fatalf("ParsePort(%q) = %+v, %v; want %+v", test.spec, got, err, test.want)
			}

			if got.String() != test.canonical {
				t.Fatalf("canonical = %q, want %q", got.String(), test.canonical)
			}
		})
	}

	for _, spec := range []string{
		"0:80", "80:0", "65536:80", "80:65536", "::1:8080:80", "[::1:8080:80", "[bad]:8080:80",
		"8080", "8080:", ":80", "8080:80/sctp", "8080:80/tcp/udp", "localhost:8080:80", "8080:80/",
	} {
		t.Run(spec, func(t *testing.T) {
			t.Parallel()

			if got, err := ParsePort(spec); err == nil {
				t.Fatalf("accepted %q: %+v", spec, got)
			}
		})
	}
}
