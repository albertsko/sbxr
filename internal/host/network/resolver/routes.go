package resolver

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"

	"github.com/miekg/dns"
)

type routes struct {
	servers  []server
	search   []string
	iface    string
	vpn      bool
	resolved string
	failed   bool
}

type server struct {
	domain, address, iface string
	port                   uint16
	order                  uint64
}

func (t *routes) selectServer(name string) (string, bool) {
	local := t.failed || t.vpn || tunnel(t.iface) || dns.CountLabel(name) <= 1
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

func resolvConf(conf *dns.ClientConfig) (routes, error) {
	var table routes

	for _, suffix := range conf.Search {
		if suffix != "." { // systemd-resolved writes "search ." for an empty list.
			table.search = append(table.search, dns.Fqdn(suffix))
		}
	}

	if len(conf.Servers) == 0 {
		return table, errors.New("missing host DNS server")
	}

	var s server

	s.domain, s.address, s.port = ".", conf.Servers[0], 53
	table.servers = append(table.servers, s)

	if s.address != "127.0.0.53" && s.address != "127.0.0.54" {
		return table, errors.New("host DNS does not use the systemd-resolved stub")
	}

	return table, nil
}

func vpnLink(kind string) bool {
	switch kind {
	case "tun", "tuntap", "wireguard", "ppp", "vti", "vti6", "xfrm":
		return true
	}

	return false
}

func (t *routes) resolvedDomains(domains, servers string) error {
	// A link or upstream change invalidates grants even when the stub stays put.
	t.resolved = domains + "\n" + servers
	if !strings.HasPrefix(domains, "Global:") || !strings.HasPrefix(servers, "Global:") {
		return errors.New("missing systemd-resolved configuration")
	}

	// Let the stub choose the longest matching link and return DNS wire TTLs.
	for line := range strings.SplitSeq(strings.TrimSpace(domains), "\n") {
		scope, values, ok := strings.Cut(line, ":")
		if !ok || (scope != "Global" && !strings.HasPrefix(scope, "Link ")) {
			return errors.New("malformed systemd-resolved domain list")
		}

		for value := range strings.FieldsSeq(values) {
			domain := strings.TrimPrefix(value, "~")
			if _, valid := dns.IsDomainName(domain); !valid || domain == "" {
				return errors.New("invalid systemd-resolved domain")
			}

			t.search = append(t.search, dns.Fqdn(domain)) // "~." routes every name to the stub.
		}
	}

	return nil
}
