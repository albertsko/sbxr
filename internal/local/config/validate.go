package config

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/albertsko/sbxr/internal/local/paths"
)

var (
	namePattern     = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	byteSizePattern = regexp.MustCompile(`^[1-9][0-9]*(KiB|MiB|GiB|TiB)$`)
	headerPattern   = regexp.MustCompile(`^[!#$%&'*+\-.^_` + "`" + `|~0-9A-Za-z]+$`)
	domainPattern   = regexp.MustCompile(`^(\*\.)?([a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
)

// ParseHostName validates and returns a host VM name.
func ParseHostName(value string) (HostName, error) {
	if !namePattern.MatchString(value) {
		return "", fmt.Errorf("invalid host name %q: use 1-63 lowercase letters, digits, and hyphens, starting with a letter", value)
	}

	return HostName(value), nil
}

// ParsePresetName validates and returns a preset name.
func ParsePresetName(value string) (PresetName, error) {
	if !namePattern.MatchString(value) {
		return "", fmt.Errorf("invalid preset name %q: use 1-63 lowercase letters, digits, and hyphens, starting with a letter", value)
	}

	return PresetName(value), nil
}

// ParseCredentialName validates and returns a credential name.
func ParseCredentialName(value string) (CredentialName, error) {
	if !namePattern.MatchString(value) {
		return "", fmt.Errorf("invalid credential name %q: use 1-63 lowercase letters, digits, and hyphens, starting with a letter", value)
	}

	return CredentialName(value), nil
}

// ValidateGlobal validates a typed global config.
func ValidateGlobal(value *GlobalConfig) error {
	var errs []error

	errs = append(errs, validateVersion(value.Version))
	if value.DefaultHost != nil {
		_, err := ParseHostName(string(*value.DefaultHost))
		errs = append(errs, err)
	}

	if value.Defaults != nil {
		errs = append(errs, validateDefaults(value.Defaults))
	}

	if value.DNS != nil {
		errs = append(errs, validateDNS(value.DNS))
	}

	return errors.Join(errs...)
}

// ValidateHost validates a typed host VM config.
func ValidateHost(value *HostConfig) error {
	var errs []error

	errs = append(errs, validateVersion(value.Version))
	errs = append(errs, validateResources(value.CPUs, value.Memory, value.Disk, value.IdleTimeout))
	errs = append(errs, validateShares(value.Shares))
	errs = append(errs, validateRegistryMirrors(value.RegistryMirrors))
	errs = append(errs, validatePresetNames(value.Presets))

	if value.Egress != nil {
		errs = append(errs, validateEgress(value.Egress))
	}

	if value.Ports != nil {
		errs = append(errs, validatePorts(value.Ports))
	}

	errs = append(errs, validateCredentials(value.Credentials))
	if value.CAKeyStore != nil && *value.CAKeyStore != CAKeyStoreFile && *value.CAKeyStore != CAKeyStoreKeychain {
		errs = append(errs, fmt.Errorf("ca_key_store %q must be %q or %q", *value.CAKeyStore, CAKeyStoreFile, CAKeyStoreKeychain))
	}

	return errors.Join(errs...)
}

// ValidatePreset validates a typed egress preset.
func ValidatePreset(value *PresetConfig) error {
	var errs []error

	errs = append(errs, validateVersion(value.Version))
	if value.Egress == nil {
		errs = append(errs, errors.New("egress is required"))
	} else {
		errs = append(errs, validateEgress(value.Egress))
	}

	return errors.Join(errs...)
}

func validateVersion(version Version) error {
	switch {
	case version == 0:
		return errors.New("version is required")
	case version > CurrentVersion:
		return fmt.Errorf("config version %d is newer than supported version %d; upgrade sbxr", version, CurrentVersion)
	case version < CurrentVersion:
		return fmt.Errorf("config version %d needs migration to version %d", version, CurrentVersion)
	default:
		return nil
	}
}

func validateDefaults(value *Defaults) error {
	errs := make([]error, 0, 2)

	errs = append(errs, validateResources(value.CPUs, value.Memory, value.DiskCap, value.IdleTimeout))
	errs = append(errs, validateRegistryMirrors(value.RegistryMirrors))

	return errors.Join(errs...)
}

func validateDNS(value *DNSConfig) error {
	if len(value.Upstreams) == 0 {
		return errors.New("dns.upstreams must contain at least one IP:port endpoint")
	}

	var errs []error

	seen := make(map[DNSUpstream]struct{}, len(value.Upstreams))
	for _, upstream := range value.Upstreams {
		endpoint, err := netip.ParseAddrPort(string(upstream))
		if err != nil || endpoint.Port() == 0 || endpoint.Addr().Zone() != "" {
			errs = append(errs, fmt.Errorf("dns upstream %q must be an IP:port endpoint with a nonzero port", upstream))
			continue
		}

		if _, ok := seen[upstream]; ok {
			errs = append(errs, fmt.Errorf("dns upstream %q is listed more than once", upstream))
		}

		seen[upstream] = struct{}{}
	}

	return errors.Join(errs...)
}

func validateResources(cpus *CPUCount, memory, disk *ByteSize, idle *Duration) error {
	var errs []error

	if cpus != nil && *cpus == 0 {
		errs = append(errs, errors.New("cpus must be at least 1"))
	}

	if memory != nil && !byteSizePattern.MatchString(string(*memory)) {
		errs = append(errs, fmt.Errorf("memory %q must be a positive KiB, MiB, GiB, or TiB size", *memory))
	}

	if disk != nil && !byteSizePattern.MatchString(string(*disk)) {
		errs = append(errs, fmt.Errorf("disk size %q must be a positive KiB, MiB, GiB, or TiB size", *disk))
	}

	if idle != nil {
		duration, err := time.ParseDuration(string(*idle))
		if err != nil || duration < 0 {
			errs = append(errs, fmt.Errorf("idle_timeout %q must be a non-negative duration", *idle))
		}
	}

	return errors.Join(errs...)
}

func validateShares(shares []Share) error {
	var errs []error

	seen := make(map[string]struct{}, len(shares))

	for _, share := range shares {
		switch {
		case share.Path == "":
			errs = append(errs, errors.New("share path must not be empty"))
		case strings.Contains(share.Path, "$"):
			errs = append(errs, fmt.Errorf("share path %q must not contain environment variables; only ~ is expanded", share.Path))
		case share.Path != "~" && !strings.HasPrefix(share.Path, "~/") && !filepath.IsAbs(share.Path):
			errs = append(errs, fmt.Errorf("share path %q must be absolute or start with ~/", share.Path))
		}

		if share.Mode != ShareReadOnly && share.Mode != ShareReadWrite {
			errs = append(errs, fmt.Errorf("share %q mode %q must be %q or %q", share.Path, share.Mode, ShareReadOnly, ShareReadWrite))
		}

		if _, ok := seen[share.Path]; ok {
			errs = append(errs, fmt.Errorf("share path %q is listed more than once", share.Path))
		}

		seen[share.Path] = struct{}{}
	}

	return errors.Join(errs...)
}

// ValidateShareExclusions rejects shares that overlap config, state, or resolved config targets.
func ValidateShareExclusions(shares []Share, protected ...string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home directory for share validation: %w", err)
	}

	protectedPaths := make([]string, 0, len(protected)*2)
	for _, path := range protected {
		if path == "" {
			continue
		}

		protectedPaths = append(protectedPaths, filepath.Clean(path))
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			protectedPaths = append(protectedPaths, resolved)
		}
	}

	for _, share := range shares {
		expanded, err := paths.ExpandHome(share.Path, home)
		if err != nil {
			return fmt.Errorf("expand share path %q: %w", share.Path, err)
		}

		sharePaths := []string{filepath.Clean(expanded)}
		if resolved, err := filepath.EvalSymlinks(expanded); err == nil {
			sharePaths = append(sharePaths, resolved)
		}

		for _, sharePath := range sharePaths {
			for _, protectedPath := range protectedPaths {
				if pathsOverlap(sharePath, protectedPath) {
					return fmt.Errorf("share %q overlaps protected sbxr path %q; choose a project directory outside config and state", share.Path, protectedPath)
				}
			}
		}
	}

	return nil
}

func pathsOverlap(left, right string) bool {
	return containsPath(left, right) || containsPath(right, left)
}

func containsPath(parent, child string) bool {
	relative, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}

	return relative == "." || relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func validateRegistryMirrors(mirrors []string) error {
	var errs []error

	for _, mirror := range mirrors {
		parsed, err := url.Parse(mirror)
		if err != nil || parsed.Host == "" || parsed.User != nil {
			errs = append(errs, invalidRegistryMirror(mirror))
			continue
		}

		switch parsed.Scheme {
		case "https":
		case "http":
			address, addressErr := netip.ParseAddr(parsed.Hostname())

			port, portErr := strconv.ParseUint(parsed.Port(), 10, 16)
			if addressErr != nil ||
				address.IsLoopback() ||
				address.IsUnspecified() ||
				address.Zone() != "" ||
				portErr != nil ||
				port == 0 {
				errs = append(errs, invalidRegistryMirror(mirror))
			}
		default:
			errs = append(errs, invalidRegistryMirror(mirror))
		}
	}

	return errors.Join(errs...)
}

func invalidRegistryMirror(mirror string) error {
	return fmt.Errorf(
		"registry mirror %q must be an https URL or an http URL with a non-loopback IP address and explicit port, without user information",
		mirror,
	)
}

func validatePresetNames(names []PresetName) error {
	var errs []error

	seen := make(map[PresetName]struct{}, len(names))

	for _, name := range names {
		_, err := ParsePresetName(string(name))
		errs = append(errs, err)

		if _, ok := seen[name]; ok {
			errs = append(errs, fmt.Errorf("preset %q is listed more than once", name))
		}

		seen[name] = struct{}{}
	}

	return errors.Join(errs...)
}

func validateEgress(policy *EgressPolicy) error {
	var errs []error

	for _, rule := range append(slices.Clone(policy.Allow), policy.Deny...) {
		value := string(rule)
		if strings.Contains(value, "://") || strings.ContainsAny(value, "?#") {
			errs = append(errs, fmt.Errorf("egress rule %q must be a domain, IP address, or CIDR prefix", value))
			continue
		}

		if _, err := netip.ParsePrefix(value); err == nil {
			continue
		}

		if _, err := netip.ParseAddr(value); err == nil {
			continue
		}

		if !domainPattern.MatchString(strings.ToLower(value)) {
			errs = append(errs, fmt.Errorf("egress rule %q must be a domain, wildcard domain, IP address, or CIDR prefix", value))
		}
	}

	return errors.Join(errs...)
}

func validatePorts(policy *PortPolicy) error {
	var errs []error

	for _, portRange := range append(slices.Clone(policy.Allow), policy.Deny...) {
		parts := strings.Split(string(portRange), "-")
		if len(parts) > 2 {
			errs = append(errs, fmt.Errorf("port range %q is invalid", portRange))
			continue
		}

		first, err := strconv.ParseUint(parts[0], 10, 16)
		if err != nil || first == 0 {
			errs = append(errs, fmt.Errorf("port range %q must contain ports from 1 through 65535", portRange))
			continue
		}

		if len(parts) == 1 {
			continue
		}

		last, err := strconv.ParseUint(parts[1], 10, 16)
		if err != nil || last == 0 || last < first {
			errs = append(errs, fmt.Errorf("port range %q must be ordered and contain ports from 1 through 65535", portRange))
		}
	}

	return errors.Join(errs...)
}

func validateCredentials(credentials []Credential) error {
	var errs []error

	seen := make(map[CredentialName]struct{}, len(credentials))

	for _, credential := range credentials {
		_, err := ParseCredentialName(string(credential.Name))
		errs = append(errs, err)

		if _, ok := seen[credential.Name]; ok {
			errs = append(errs, fmt.Errorf("credential %q is listed more than once", credential.Name))
		}

		seen[credential.Name] = struct{}{}

		if !domainPattern.MatchString(strings.ToLower(credential.Domain)) {
			errs = append(errs, fmt.Errorf("credential %q domain %q is invalid", credential.Name, credential.Domain))
		}

		if !headerPattern.MatchString(credential.Header) {
			errs = append(errs, fmt.Errorf("credential %q header %q is invalid", credential.Name, credential.Header))
		}

		if strings.Count(credential.Template, "{secret}") != 1 {
			errs = append(errs, fmt.Errorf("credential %q template must contain {secret} exactly once", credential.Name))
		}

		if credential.TTL != nil {
			ttl, err := time.ParseDuration(string(*credential.TTL))
			if err != nil || ttl < 0 {
				errs = append(errs, fmt.Errorf("credential %q ttl %q must be a non-negative duration", credential.Name, *credential.TTL))
			}
		}

		errs = append(errs, validateCredentialSource(credential.Name, &credential.Source))
	}

	return errors.Join(errs...)
}

func validateCredentialSource(name CredentialName, source *CredentialSource) error {
	count := 0
	if source.Keychain != nil {
		count++
	}

	if source.Command != nil {
		count++
	}

	if source.File != nil {
		count++
	}

	if count != 1 {
		return fmt.Errorf("credential %q must configure exactly one of source.keychain, source.command, or source.file", name)
	}

	switch {
	case source.Keychain != nil:
		if source.Keychain.Service == "" || source.Keychain.Account == "" {
			return fmt.Errorf("credential %q keychain service and account are required", name)
		}
	case source.Command != nil:
		if len(source.Command.Argv) == 0 || source.Command.Argv[0] == "" || !filepath.IsAbs(source.Command.Argv[0]) {
			return fmt.Errorf("credential %q command argv[0] must be an absolute path", name)
		}

		if source.Command.Timeout != nil {
			timeout, err := time.ParseDuration(string(*source.Command.Timeout))
			if err != nil || timeout <= 0 {
				return fmt.Errorf("credential %q command timeout %q must be a positive duration", name, *source.Command.Timeout)
			}
		}
	case source.File != nil:
		if source.File.Path == "" || !filepath.IsAbs(source.File.Path) {
			return fmt.Errorf("credential %q file path must be absolute", name)
		}
	}

	return nil
}
