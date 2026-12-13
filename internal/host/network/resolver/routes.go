package resolver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/miekg/dns"
)

type routes struct {
	servers []server
	search  []string
	iface   string
	failed  bool
}

type server struct {
	domain, address, iface string
	port                   uint16
	order                  uint64
}

func (t *routes) selectServer(name string) (string, bool) {
	local := t.failed || tunnel(t.iface) || dns.CountLabel(name) <= 1
	for _, suffix := range []string{"local.", "home.arpa.", "internal.", "lan."} {
		local = local || dns.IsSubDomain(suffix, name)
	}

	for _, suffix := range t.search {
		local = local || dns.IsSubDomain(suffix, name)
	}

	var best server

	length := -1

	for _, s := range t.servers {
		if !dns.IsSubDomain(s.domain, name) {
			continue
		}

		n := dns.CountLabel(s.domain)
		if n > length || (n == length && s.order < best.order) {
			best, length = s, n
		}
	}

	if best.address == "" {
		return "", true
	}

	return net.JoinHostPort(best.address, strconv.Itoa(int(best.port))), local || length > 0 || tunnel(best.iface)
}

func discover(ctx context.Context) (routes, error) {
	if runtime.GOOS != "darwin" {
		return resolvConf()
	}

	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	data, err := exec.CommandContext(ctx, "/usr/sbin/scutil", "--dns").Output()
	if err != nil {
		return routes{}, fmt.Errorf("read macOS DNS configuration: %w", err)
	}

	table, err := parseDNS(string(data))
	if err != nil {
		return table, err
	}

	// A VPN can install two /1 routes without replacing the /0 route.
	data, err = exec.CommandContext(ctx, "/sbin/route", "-n", "get", "1.1.1.2").Output()
	if err != nil {
		return table, fmt.Errorf("read macOS default interface: %w", err)
	}

	table.iface, err = routeInterface(string(data))

	return table, err
}

func routeInterface(output string) (string, error) {
	for line := range strings.SplitSeq(output, "\n") {
		if iface, ok := strings.CutPrefix(strings.TrimSpace(line), "interface:"); ok {
			iface = strings.TrimSpace(iface)
			if iface != "" {
				return iface, nil
			}
		}
	}

	return "", errors.New("route has no interface")
}

func tunnel(iface string) bool {
	for _, prefix := range []string{"utun", "tun", "ppp", "ipsec", "tap", "wg"} {
		if strings.HasPrefix(iface, prefix) {
			return true
		}
	}

	return false
}

func parseDNS(output string) (routes, error) {
	var (
		table   routes
		current *server
	)

	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "DNS configuration (") {
			break // Scoped resolvers apply only to interface-bound queries.
		}

		if strings.HasPrefix(line, "resolver #") {
			table.servers = append(table.servers, server{})
			current = &table.servers[len(table.servers)-1]
			current.domain = "."
			current.port = 53

			continue
		}

		if current == nil || line == "" {
			continue
		}

		key, value, ok := strings.Cut(line, ":")
		if !ok {
			return routes{}, errors.New("malformed scutil resolver")
		}

		if err := table.field(current, strings.TrimSpace(key), strings.TrimSpace(value)); err != nil {
			return routes{}, err
		}
	}

	for _, s := range table.servers {
		if s.domain == "." && s.address != "" {
			return table, nil
		}
	}

	return table, errors.New("missing default DNS resolver")
}

func (t *routes) field(s *server, key, value string) error {
	switch {
	case key == "domain" || strings.HasPrefix(key, "search domain["):
		suffix := dns.Fqdn(strings.ToLower(value))
		if _, ok := dns.IsDomainName(suffix); !ok || value == "" {
			return errors.New("invalid resolver domain")
		}

		if key == "domain" {
			s.domain = suffix
			return nil
		}

		t.search = append(t.search, suffix)
	case strings.HasPrefix(key, "nameserver[") && s.address == "":
		addr, err := netip.ParseAddr(value)
		if err != nil {
			return fmt.Errorf("invalid DNS server: %w", err)
		}

		s.address = addr.String()
	case key == "port":
		port, err := strconv.ParseUint(value, 10, 16)
		if err != nil || port == 0 {
			return errors.New("invalid resolver port")
		}

		s.port = uint16(port)
	case key == "order":
		order, err := strconv.ParseUint(value, 10, 32)
		if err != nil {
			return fmt.Errorf("invalid resolver order: %w", err)
		}

		s.order = order
	case key == "if_index":
		_, iface, _ := strings.Cut(value, "(")
		s.iface = strings.TrimSuffix(iface, ")")
	}

	return nil
}

func resolvConf() (routes, error) {
	conf, err := dns.ClientConfigFromFile("/etc/resolv.conf")
	if err != nil {
		return routes{}, fmt.Errorf("read host DNS configuration: %w", err)
	}

	var table routes
	for _, suffix := range conf.Search {
		table.search = append(table.search, dns.Fqdn(suffix))
	}

	if len(conf.Servers) > 0 {
		var s server

		s.domain, s.address, s.port = ".", conf.Servers[0], 53
		table.servers = append(table.servers, s)
	}

	return table, errors.New("split DNS discovery requires macOS")
}
