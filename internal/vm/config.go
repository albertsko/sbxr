// Package vm defines persistent VM configuration.
package vm

import (
	"errors"
	"math"
	"regexp"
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

// DefaultConfig returns explicit P1 defaults for a resolved image and architecture.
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
		Egress:      Egress{Mode: "all"},
		DNS:         DNS{Mode: "auto", PrivateDomains: []string{}},
		Credentials: []Credential{},
	}
}

// Validate checks the persistent definition before it is used by P1.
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

	if c.Egress.Mode != "all" {
		return errors.New("egress mode is not supported until P2; use all")
	}

	if c.DNS.Mode != "auto" {
		return errors.New("DNS mode is not supported until P2; use auto")
	}

	if len(c.DNS.PrivateDomains) != 0 {
		return errors.New("private DNS domains are not supported until P2")
	}

	if len(c.Ports) != 0 {
		return errors.New("published ports are not supported until P2")
	}

	if len(c.Credentials) != 0 {
		return errors.New("credentials are not supported until P3")
	}

	return nil
}
