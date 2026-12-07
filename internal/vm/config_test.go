package vm_test

import (
	"encoding/json/v2"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/vm"
)

const portTCP = "tcp"

const hostnameMode = "hostnames"

func TestDefaults(t *testing.T) {
	t.Parallel()

	image := vm.Image{Ref: "example.test/workload:latest", Digest: "sha256:" + strings.Repeat("a", 64)}

	c := vm.DefaultConfig(image, "arm64")
	if c.Version != 1 || c.Image.Ref != image.Ref || c.Arch != "arm64" || c.CPUs != 2 || c.MemoryMiB != 2048 ||
		c.DiskGiB != 64 ||
		c.Autostart ||
		c.Egress.Mode != hostnameMode ||
		c.DNS.Mode != "auto" {
		t.Fatalf("unexpected defaults: %+v", c)
	}

	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}

	for _, field := range []string{`"ports":[]`, `"credentials":[]`, `"private_domains":[]`} {
		if !strings.Contains(string(data), field) {
			t.Fatalf("missing explicit empty list %s: %s", field, data)
		}
	}
}

func TestValidation(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		edit func(*vm.Config)
	}{
		{"credentials", func(c *vm.Config) {
			c.Credentials = []vm.Credential{
				{Host: "*.api.test", Header: "Authorization", Template: "Bearer {secret}", Secret: "token"},
			}
		}},
		{"ports", func(c *vm.Config) {
			c.Ports = []vm.Port{{HostAddr: "127.0.0.1", HostPort: 0, GuestPort: 80, Proto: portTCP}}
		}},
		{"private_dns", func(c *vm.Config) { c.DNS.PrivateDomains = []string{"*.private.test"} }},
		{"dns", func(c *vm.Config) { c.DNS.Mode = "invalid" }},
		{"egress", func(c *vm.Config) { c.Egress.Mode = "unknown" }},
		{"digest_hex", func(c *vm.Config) { c.Image.Digest = "sha256:" + strings.Repeat("z", 64) }},
		{"digest_uppercase", func(c *vm.Config) { c.Image.Digest = "sha256:" + strings.Repeat("A", 64) }},
		{"negative_cpu", func(c *vm.Config) { c.CPUs = -1 }},
		{"zero_memory", func(c *vm.Config) { c.MemoryMiB = 0 }},
		{"negative_disk", func(c *vm.Config) { c.DiskGiB = -1 }},
		{"digest", func(c *vm.Config) { c.Image.Digest = "sha256:abc" }},
		{"image_ref", func(c *vm.Config) { c.Image.Ref = "" }},
		{"disk_overflow", func(c *vm.Config) { c.DiskGiB = 1 << 33 }},
		{"version", func(c *vm.Config) { c.Version = 2 }},
		{"arch", func(c *vm.Config) { c.Arch = "386" }},
		{"host_arch", func(c *vm.Config) { c.Arch = "amd64" }},
		{"zero_cpu", func(c *vm.Config) { c.CPUs = 0 }},
		{"cpu_overflow", func(c *vm.Config) { c.CPUs = 256 }},
		{"negative_memory", func(c *vm.Config) { c.MemoryMiB = -1 }},
		{"memory_overflow", func(c *vm.Config) { c.MemoryMiB = 1 << 32 }},
		{"zero_disk", func(c *vm.Config) { c.DiskGiB = 0 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c := validConfig()
			tc.edit(&c)

			if err := c.Validate("arm64"); err == nil {
				t.Fatal("invalid configuration accepted")
			}
		})
	}
}

func validConfig() vm.Config {
	return vm.DefaultConfig(
		vm.Image{Ref: "example.test/workload:latest", Digest: "sha256:" + strings.Repeat("a", 64)},
		"arm64",
	)
}

func TestSupportedConfig(t *testing.T) {
	t.Parallel()

	for _, arch := range []string{"arm64", "amd64"} {
		c := validConfig()
		c.Arch = arch

		c.Autostart = true
		if err := c.Validate(arch); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDNSConfig(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"auto", "host", "cloudflare"} {
		c := validConfig()

		c.DNS = vm.DNS{Mode: mode, PrivateDomains: []string{"corp.example", "CORP.EXAMPLE."}}
		if err := c.Validate("arm64"); err != nil {
			t.Errorf("%s: %v", mode, err)
		}
	}

	for _, suffix := range []string{
		"", ".", "*.example", "https://example.com", "a..b", " example.com", "example.com/",
	} {
		c := validConfig()

		c.DNS.PrivateDomains = []string{suffix}
		if err := c.Validate("arm64"); err == nil {
			t.Errorf("invalid suffix %q accepted", suffix)
		}
	}
}

func TestEgressModes(t *testing.T) {
	t.Parallel()

	c := validConfig()
	if c.Egress.Mode != hostnameMode {
		t.Errorf("default egress = %q, want hostnames", c.Egress.Mode)
	}

	for _, mode := range []string{hostnameMode, "all", "none"} {
		c.Egress.Mode = mode
		if err := c.Validate("arm64"); err != nil {
			t.Errorf("%s: %v", mode, err)
		}
	}

	for _, mode := range []string{"unknown", ""} {
		c.Egress.Mode = mode
		if err := c.Validate("arm64"); err == nil {
			t.Errorf("invalid mode %q accepted", mode)
		}
	}
}

func TestPublishedPortConfig(t *testing.T) {
	t.Parallel()

	for _, p := range []vm.Port{
		{HostPort: 8080, GuestPort: 80},
		{HostAddr: "::1", HostPort: 65535, GuestPort: 65535, Proto: "udp"},
		{HostAddr: "0.0.0.0", HostPort: 1, GuestPort: 1, Proto: portTCP},
	} {
		c := validConfig()

		c.Ports = []vm.Port{p}
		if err := c.Validate("arm64"); err != nil {
			t.Errorf("valid port rejected: %v", err)
		}

		if c.Ports[0] != p {
			t.Fatal("validation changed saved ports")
		}
	}
}

func TestPortNormalized(t *testing.T) {
	t.Parallel()

	p, err := (vm.Port{HostPort: 8080, GuestPort: 80}).Normalized()
	if err != nil || p != (vm.Port{HostAddr: "127.0.0.1", HostPort: 8080, GuestPort: 80, Proto: portTCP}) {
		t.Fatalf("defaults = %+v, %v", p, err)
	}

	for _, p := range []vm.Port{
		{HostPort: 0, GuestPort: 80},
		{HostPort: 80, GuestPort: 0},
		{HostAddr: "localhost", HostPort: 80, GuestPort: 80},
		{HostAddr: "[::1]", HostPort: 80, GuestPort: 80},
		{HostPort: 80, GuestPort: 80, Proto: "sctp"},
	} {
		if _, err := p.Normalized(); err == nil {
			t.Errorf("invalid port accepted: %+v", p)
		}
	}
}
