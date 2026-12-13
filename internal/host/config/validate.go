package config

import (
	"errors"
	"fmt"
	"math"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

var (
	label       = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	sizePattern = regexp.MustCompile(`(?i)^([0-9]+)([mg])(?:ib)?$`)
)

func ValidateName(name string) error {
	if !label.MatchString(name) {
		return fmt.Errorf("invalid VM name %q: use 1-63 lowercase letters, digits or internal hyphens", name)
	}

	return nil
}

// ParseSize returns a positive number of bytes that fits a disk file offset.
func ParseSize(size string) (int64, error) {
	match := sizePattern.FindStringSubmatch(size)
	if match == nil {
		return 0, fmt.Errorf("invalid size %q: use a whole number with M, G, MiB or GiB", size)
	}

	unit := int64(1 << 20)
	if strings.EqualFold(match[2], "g") {
		unit <<= 10
	}

	n, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil || n <= 0 || n > math.MaxInt64/unit {
		return 0, fmt.Errorf("size %q out of range", size)
	}

	return n * unit, nil
}

func formatSize(n int64) string {
	if n%(1<<30) == 0 {
		return fmt.Sprintf("%dGiB", n>>30)
	}

	return fmt.Sprintf("%dMiB", n>>20)
}

func validateDomain(name string) error {
	if _, err := netip.ParseAddr(name); err == nil || len(name) > 253 {
		return fmt.Errorf("expected a domain name, got %q", name)
	}

	for part := range strings.SplitSeq(name, ".") {
		if !label.MatchString(part) {
			return fmt.Errorf("invalid domain %q", name)
		}
	}

	return nil
}

func port(value string) bool {
	n, err := strconv.ParseUint(value, 10, 16)

	return err == nil && n > 0
}

func validatePorts(specs []string) error {
	seen := make(map[string][]netip.Addr)

	for _, spec := range specs {
		mapping, protocol, ok := strings.Cut(spec, "/")
		if !ok {
			protocol = "tcp"
		}

		i := strings.LastIndexByte(mapping, ':')
		if i < 0 || !port(mapping[i+1:]) || protocol != "tcp" && protocol != "udp" {
			return fmt.Errorf("invalid port mapping %q", spec)
		}

		host := mapping[:i]
		if !strings.Contains(host, ":") {
			host = "127.0.0.1:" + host
		}

		addr, err := netip.ParseAddrPort(host)
		if err != nil || addr.Port() == 0 {
			return fmt.Errorf("invalid host address or port in %q", spec)
		}

		ip := addr.Addr().Unmap()
		key := fmt.Sprintf("%d/%s", addr.Port(), protocol)

		for _, other := range seen[key] {
			if other == ip || other.IsUnspecified() || ip.IsUnspecified() {
				return fmt.Errorf("conflicting port mapping %q", spec)
			}
		}

		seen[key] = append(seen[key], ip)
	}

	return nil
}

func (s Settings) Validate() error {
	if s.Version != 1 {
		return fmt.Errorf("unsupported settings version %d: expected 1", s.Version)
	}

	// libkrun takes an unsigned byte for CPUs and a uint32 for memory in MiB.
	if s.CPU < 1 || s.CPU > math.MaxUint8 {
		return errors.New("cpu must be between 1 and 255")
	}

	mem, err := ParseSize(s.Mem)
	if err != nil {
		return fmt.Errorf("mem: %w", err)
	}

	if mem>>20 > math.MaxUint32 {
		return errors.New("memory exceeds 4294967295MiB")
	}

	if !slices.Contains([]string{"auto", "host", "cloudflare", "quad9"}, s.DNS) {
		return fmt.Errorf("invalid DNS mode %q", s.DNS)
	}

	if !slices.Contains([]string{"hostnames", "allowlist", "all", "none"}, s.Egress) {
		return fmt.Errorf("invalid egress mode %q", s.Egress)
	}

	for _, domain := range slices.Concat(s.PrivateDomains, s.AllowedDomains) {
		if err := validateDomain(domain); err != nil {
			return err
		}
	}

	for _, c := range s.Credentials {
		if err := validateDomain(c.Host); err != nil {
			return err
		}

		if (c.Env == "") == (len(c.Command) == 0) || c.Env != "" && s.Autostart {
			return fmt.Errorf("choose one provider for %s, environment variables require manual start", c.Host)
		}
	}

	return validatePorts(s.Publish)
}

func sorted(items []string) []string {
	out := slices.Clone(items)
	slices.Sort(out)

	return out
}

func encode(s Settings) ([]byte, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}

	mem, _ := ParseSize(s.Mem)
	s.Mem = formatSize(mem)
	s.AllowedDomains = sorted(s.AllowedDomains)
	s.PrivateDomains = sorted(s.PrivateDomains)
	s.Publish = sorted(s.Publish)
	s.Credentials = slices.Clone(s.Credentials)
	slices.SortFunc(s.Credentials, func(a, b Credential) int { return strings.Compare(a.Host, b.Host) })

	data, err := yaml.Dump(s, yaml.WithIndent(2))
	if err != nil {
		return nil, fmt.Errorf("encode settings: %w", err)
	}

	return data, nil
}

func decode(data []byte) (Settings, error) {
	var docs []Settings
	if err := yaml.Load(data, &docs, yaml.WithKnownFields(), yaml.WithAllDocuments()); err != nil {
		return Settings{}, fmt.Errorf("decode settings: %w", err)
	}

	if len(docs) != 1 {
		return Settings{}, errors.New("expected exactly one settings document")
	}

	return docs[0], docs[0].Validate()
}
