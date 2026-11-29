// Package dnsconfig reads and watches the Linux resolver configuration.
package dnsconfig

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"
)

const (
	resolvConfPath       = "/etc/resolv.conf"
	systemdResolvedPath  = "/run/systemd/resolve/resolv.conf"
	resolverPollInterval = 100 * time.Millisecond
	dnsPort              = 53
)

var systemdStub = netip.MustParseAddr("127.0.0.53")

// Scope maps domain suffixes to DNS servers.
type Scope struct {
	Domains []string
	Servers []netip.AddrPort
}

// Config is the physical host's DNS server configuration.
type Config struct {
	Default []netip.AddrPort
	Scoped  []Scope
}

// Read reads the current Linux resolver configuration.
func Read(ctx context.Context) (Config, error) {
	if err := ctx.Err(); err != nil {
		return Config{}, fmt.Errorf("read DNS configuration: %w", err)
	}

	return readPaths(resolvConfPath, systemdResolvedPath)
}

// Watch calls onChange after the resolver file or its target is replaced.
func Watch(ctx context.Context, onChange func()) error {
	return watchPath(ctx, resolvConfPath, systemdResolvedPath, onChange)
}

// ServersFor returns servers for the longest matching domain scope.
func (c Config) ServersFor(name string) []netip.AddrPort {
	name = normalizeName(name)
	best := -1

	var servers []netip.AddrPort

	for _, scope := range c.Scoped {
		for _, domain := range scope.Domains {
			domain = normalizeName(domain)
			if !domainMatches(name, domain) {
				continue
			}

			if len(domain) < best {
				continue
			}

			if len(domain) > best {
				best = len(domain)
				servers = servers[:0]
			}

			servers = appendUnique(servers, scope.Servers...)
		}
	}

	if best >= 0 {
		return slices.Clone(servers)
	}

	return slices.Clone(c.Default)
}

func readPaths(path, resolvedPath string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read %s: %w", path, err)
	}

	config, err := parse(bytes.NewReader(data))
	if err != nil {
		return Config{}, fmt.Errorf("parse %s: %w", path, err)
	}

	if !containsServer(config.Default, systemdStub) {
		return config, nil
	}

	resolved, err := os.ReadFile(resolvedPath)
	if errors.Is(err, os.ErrNotExist) {
		return config, nil
	}

	if err != nil {
		return Config{}, fmt.Errorf("read systemd-resolved config %s: %w", resolvedPath, err)
	}

	config, err = parse(bytes.NewReader(resolved))
	if err != nil {
		return Config{}, fmt.Errorf("parse systemd-resolved config %s: %w", resolvedPath, err)
	}

	return config, nil
}

func parse(reader io.Reader) (Config, error) {
	var config Config

	scanner := bufio.NewScanner(reader)

	lineNumber := 0
	for scanner.Scan() {
		lineNumber++

		fields := strings.Fields(scanner.Text())
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") ||
			strings.HasPrefix(fields[0], ";") {
			continue
		}

		if fields[0] != "nameserver" {
			continue
		}

		if len(fields) < 2 {
			return Config{}, fmt.Errorf("line %d: nameserver has no address", lineNumber)
		}

		addr, err := netip.ParseAddr(fields[1])
		if err != nil {
			return Config{}, fmt.Errorf(
				"line %d: parse nameserver %q: %w",
				lineNumber,
				fields[1],
				err,
			)
		}

		server := netip.AddrPortFrom(addr.Unmap(), dnsPort)
		config.Default = appendUnique(config.Default, server)
	}

	if err := scanner.Err(); err != nil {
		return Config{}, fmt.Errorf("scan resolver configuration: %w", err)
	}

	return config, nil
}

type fileSnapshot struct {
	linkInfo   os.FileInfo
	targetInfo os.FileInfo
	digest     [sha256.Size]byte
}

type resolverSnapshot struct {
	primary  fileSnapshot
	resolved *fileSnapshot
}

func watchPath(ctx context.Context, path, resolvedPath string, onChange func()) error {
	return watchPathReady(ctx, path, resolvedPath, onChange, nil)
}

func watchPathReady(
	ctx context.Context,
	path string,
	resolvedPath string,
	onChange func(),
	ready chan<- struct{},
) error {
	if onChange == nil {
		return errors.New("DNS configuration change callback is nil")
	}

	previous, err := takeResolverSnapshot(path, resolvedPath)
	if err != nil {
		return err
	}

	if ready != nil {
		close(ready)
	}

	ticker := time.NewTicker(resolverPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			current, err := takeResolverSnapshot(path, resolvedPath)
			if err != nil {
				return err
			}

			if sameResolverSnapshot(previous, current) {
				continue
			}

			previous = current

			onChange()
		}
	}
}

func takeResolverSnapshot(path, resolvedPath string) (resolverSnapshot, error) {
	primary, data, err := takeFileSnapshot(path)
	if err != nil {
		return resolverSnapshot{}, fmt.Errorf("snapshot %s: %w", path, err)
	}

	config, err := parse(bytes.NewReader(data))
	if err != nil {
		return resolverSnapshot{}, fmt.Errorf("parse %s while watching: %w", path, err)
	}

	snapshot := resolverSnapshot{primary: primary, resolved: nil}
	if !containsServer(config.Default, systemdStub) {
		return snapshot, nil
	}

	resolved, _, err := takeFileSnapshot(resolvedPath)
	if errors.Is(err, os.ErrNotExist) {
		return snapshot, nil
	}

	if err != nil {
		return resolverSnapshot{}, fmt.Errorf("snapshot %s: %w", resolvedPath, err)
	}

	snapshot.resolved = &resolved

	return snapshot, nil
}

func takeFileSnapshot(path string) (fileSnapshot, []byte, error) {
	linkInfo, err := os.Lstat(path)
	if err != nil {
		return fileSnapshot{}, nil, fmt.Errorf("inspect resolver link %s: %w", path, err)
	}

	targetInfo, err := os.Stat(path)
	if err != nil {
		return fileSnapshot{}, nil, fmt.Errorf("inspect resolver target %s: %w", path, err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return fileSnapshot{}, nil, fmt.Errorf("read resolver file %s: %w", path, err)
	}

	return fileSnapshot{
		linkInfo:   linkInfo,
		targetInfo: targetInfo,
		digest:     sha256.Sum256(data),
	}, data, nil
}

func sameResolverSnapshot(left, right resolverSnapshot) bool {
	if !sameFileSnapshot(left.primary, right.primary) {
		return false
	}

	if left.resolved == nil || right.resolved == nil {
		return left.resolved == nil && right.resolved == nil
	}

	return sameFileSnapshot(*left.resolved, *right.resolved)
}

func sameFileSnapshot(left, right fileSnapshot) bool {
	return os.SameFile(left.linkInfo, right.linkInfo) &&
		os.SameFile(left.targetInfo, right.targetInfo) &&
		left.digest == right.digest
}

func containsServer(servers []netip.AddrPort, addr netip.Addr) bool {
	return slices.ContainsFunc(servers, func(server netip.AddrPort) bool {
		return server.Addr().Unmap() == addr
	})
}

func appendUnique(servers []netip.AddrPort, additions ...netip.AddrPort) []netip.AddrPort {
	for _, addition := range additions {
		if slices.Contains(servers, addition) {
			continue
		}

		servers = append(servers, addition)
	}

	return servers
}

func normalizeName(name string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
}

func domainMatches(name, domain string) bool {
	if domain == "" {
		return true
	}

	return name == domain || strings.HasSuffix(name, "."+domain)
}
