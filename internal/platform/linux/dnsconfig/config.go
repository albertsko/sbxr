// Package dnsconfig reads and watches the Linux resolver configuration.
package dnsconfig

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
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

// Scope maps domain suffixes to DNS servers. Lower Order wins for equal suffixes.
type Scope struct {
	Domains []string
	Servers []netip.AddrPort
	Order   int32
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

// Watch calls onChange when effective DNS state or read availability changes.
// The callback must return promptly.
func Watch(ctx context.Context, onChange func()) error {
	return watchPath(ctx, resolvConfPath, systemdResolvedPath, onChange)
}

// ServersFor returns servers for the longest matching domain scope.
func (c Config) ServersFor(name string) []netip.AddrPort {
	name = normalizeName(name)
	best := -1
	bestOrder := int32(math.MaxInt32)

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
				bestOrder = scope.Order
				servers = servers[:0]
			}

			if scope.Order > bestOrder {
				continue
			}

			if scope.Order < bestOrder {
				bestOrder = scope.Order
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

	previous, err := readPaths(path, resolvedPath)
	available := err == nil

	if ready != nil {
		close(ready)
	}

	ticker := time.NewTicker(resolverPollInterval)
	defer ticker.Stop()

	if !available {
		onChange()
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			current, err := readPaths(path, resolvedPath)
			if err != nil {
				if available {
					available = false

					onChange()
				}

				continue
			}

			if !available {
				available = true
				previous = current

				onChange()

				continue
			}

			if configsEqual(previous, current) {
				continue
			}

			previous = current

			onChange()
		}
	}
}

func configsEqual(left, right Config) bool {
	return slices.Equal(left.Default, right.Default) &&
		slices.EqualFunc(left.Scoped, right.Scoped, func(left, right Scope) bool {
			return slices.Equal(left.Domains, right.Domains) &&
				slices.Equal(left.Servers, right.Servers) &&
				left.Order == right.Order
		})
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
