//go:build darwin

package daemon

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/albertsko/sbxr/internal/platform/darwin/dnsconfig"
)

func readPhysicalDNS(ctx context.Context) (dnsconfig.Config, error) {
	config, err := dnsconfig.Read(ctx)
	if err != nil {
		return dnsconfig.Config{}, fmt.Errorf("read macOS DNS configuration: %w", err)
	}

	return config, nil
}

func systemDNSServers(ctx context.Context, name string) ([]netip.AddrPort, error) {
	config, err := readPhysicalDNS(ctx)
	if err != nil {
		return nil, fmt.Errorf("read macOS DNS configuration: %w", err)
	}

	return config.ServersFor(name), nil
}
