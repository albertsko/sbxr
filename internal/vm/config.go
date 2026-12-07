// Package vm defines persistent VM configuration.
package vm

import (
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

// Config is the versioned content of vm.json.
type Config struct {
	Version     int          `json:"version"`
	Image       Image        `json:"image"`
	Arch        string       `json:"arch"`
	CPUs        int64        `json:"cpus"`
	MemoryMiB   int64        `json:"memory_mib"`
	DiskGiB     int64        `json:"disk_gib"`
	Autostart   bool         `json:"autostart"`
	Ports       []Port       `json:"ports"`
	Egress      Egress       `json:"egress"`
	DNS         DNS          `json:"dns"`
	Credentials []Credential `json:"credentials"`
}

// Image records the resolved source image and its workload configuration.
type Image struct {
	Ref    string      `json:"ref"`
	Digest string      `json:"digest"`
	Config ImageConfig `json:"config"`
}

// ImageConfig preserves the OCI workload defaults.
type ImageConfig struct {
	Entrypoint []string `json:"entrypoint"`
	Cmd        []string `json:"cmd"`
	Env        []string `json:"env"`
	WorkingDir string   `json:"working_dir"`
	User       string   `json:"user"`
	StopSignal string   `json:"stop_signal"`
}

// Port is a published guest port.
type Port struct {
	HostAddr  string `json:"host_addr"`
	HostPort  uint16 `json:"host_port"`
	GuestPort uint16 `json:"guest_port"`
	Proto     string `json:"proto"`
}

// Egress selects outbound network policy.
type Egress struct {
	Mode string `json:"mode"`
}

// DNS selects resolver policy.
type DNS struct {
	Mode           string   `json:"mode"`
	PrivateDomains []string `json:"private_domains"`
}

// Credential identifies a host-specific secret injection rule.
type Credential struct {
	Host     string `json:"host"`
	Header   string `json:"header"`
	Template string `json:"template"`
	Secret   string `json:"secret"`
}

// DefaultConfig returns explicit defaults for a resolved image and architecture.
func DefaultConfig(image Image, arch string) Config {
	return Config{
		Version:     1,
		Image:       image,
		Arch:        arch,
		CPUs:        2,
		MemoryMiB:   2048,
		DiskGiB:     64,
		Autostart:   false,
		Ports:       []Port{},
		Egress:      Egress{Mode: "hostnames"},
		DNS:         DNS{Mode: "auto", PrivateDomains: []string{}},
		Credentials: []Credential{},
	}
}

// Validate checks the persistent definition before it is used.
func (c Config) Validate(hostArch string) error {
	if c.Version != 1 {
		return errors.New("unsupported vm.json version")
	}

	if c.Arch != "arm64" && c.Arch != "amd64" {
		return errors.New("unsupported architecture")
	}

	if c.Arch != hostArch {
		return errors.New("VM architecture does not match host architecture")
	}

	if c.CPUs <= 0 {
		return errors.New("cpus must be positive")
	}

	if c.CPUs > math.MaxUint8 {
		return errors.New("cpus exceeds VMM limit")
	}

	if c.MemoryMiB <= 0 {
		return errors.New("memory_mib must be positive")
	}

	if c.MemoryMiB > math.MaxUint32 {
		return errors.New("memory_mib exceeds VMM limit")
	}

	if c.DiskGiB <= 0 {
		return errors.New("disk_gib must be positive")
	}

	if c.DiskGiB > math.MaxInt64>>30 {
		return errors.New("disk_gib exceeds file size limit")
	}

	if c.Image.Ref == "" {
		return errors.New("image ref is required")
	}

	if !regexp.MustCompile(`^sha256:[0-9a-f]{64}$`).MatchString(c.Image.Digest) {
		return errors.New("image digest must be sha256 followed by 64 lowercase hex digits")
	}

	if c.Egress.Mode != "all" && c.Egress.Mode != "hostnames" && c.Egress.Mode != "none" {
		return errors.New("egress mode must be hostnames, all or none")
	}

	if c.DNS.Mode != "auto" && c.DNS.Mode != "host" && c.DNS.Mode != "cloudflare" {
		return errors.New("DNS mode must be auto, host or cloudflare")
	}

	for _, domain := range c.DNS.PrivateDomains {
		if !validDNSSuffix(domain) {
			return errors.New("private DNS domains must be nonempty domain suffixes")
		}
	}

	for _, port := range c.Ports {
		if _, err := port.Normalized(); err != nil {
			return err
		}
	}

	hosts := make(map[string]bool, len(c.Credentials))
	for _, rule := range c.Credentials {
		normalized, err := rule.Normalized()
		if err != nil {
			return err
		}

		if hosts[normalized.Host] {
			return errors.New("duplicate credential host")
		}

		hosts[normalized.Host] = true
	}

	return nil
}

func validDNSSuffix(domain string) bool {
	domain = strings.TrimSuffix(domain, ".")
	if len(domain) == 0 || len(domain) > 253 {
		return false
	}

	for label := range strings.SplitSeq(domain, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}

		for _, char := range label {
			if (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') && (char < '0' || char > '9') && char != '-' &&
				char != '_' {
				return false
			}
		}
	}

	return true
}

// Normalized validates a published port and supplies defaults without changing the saved value.
func (p Port) Normalized() (Port, error) {
	if p.HostAddr == "" {
		p.HostAddr = "127.0.0.1"
	}

	if p.Proto == "" {
		p.Proto = portTCP
	}

	address, err := netip.ParseAddr(p.HostAddr)
	if err != nil {
		return Port{}, fmt.Errorf("published host address must be numeric: %w", err)
	}

	p.HostAddr = address.Unmap().String()
	if p.Proto != portTCP && p.Proto != "udp" {
		return Port{}, errors.New("published protocol must be tcp or udp")
	}

	if p.HostPort == 0 || p.GuestPort == 0 {
		return Port{}, errors.New("published ports must be between 1 and 65535")
	}

	return p, nil
}

// ParsePort parses [host-address:]host-port:guest-port[/tcp|udp].
func ParsePort(spec string) (Port, error) {
	addressPorts, protocol, found := strings.Cut(spec, "/")
	if !found {
		protocol = portTCP
	}

	host, guest, found := strings.Cut(addressPorts, ":")
	if !found {
		return Port{}, errors.New("published port requires host and guest ports")
	}

	address := "127.0.0.1"

	if strings.Contains(guest, ":") {
		split := strings.LastIndexByte(addressPorts, ':')

		var err error

		address, host, err = net.SplitHostPort(addressPorts[:split])
		if err != nil {
			return Port{}, fmt.Errorf("parse published address: %w", err)
		}

		guest = addressPorts[split+1:]

		if address == "" {
			return Port{}, errors.New("published host address must be numeric")
		}
	}

	hostPort, err := strconv.ParseUint(host, 10, 16)
	if err != nil {
		return Port{}, fmt.Errorf("parse published host port: %w", err)
	}

	guestPort, err := strconv.ParseUint(guest, 10, 16)
	if err != nil {
		return Port{}, fmt.Errorf("parse published guest port: %w", err)
	}

	if protocol == "" {
		return Port{}, errors.New("published protocol must be tcp or udp")
	}

	return (Port{
		HostAddr: address, HostPort: uint16(hostPort), GuestPort: uint16(guestPort), Proto: protocol,
	}).Normalized()
}

// String returns the canonical published port specification for a valid port.
func (p Port) String() string {
	normalized, err := p.Normalized()
	if err != nil {
		return ""
	}

	return net.JoinHostPort(normalized.HostAddr, strconv.Itoa(int(normalized.HostPort))) + ":" +
		strconv.Itoa(int(normalized.GuestPort)) + "/" + normalized.Proto
}

const portTCP = "tcp"
