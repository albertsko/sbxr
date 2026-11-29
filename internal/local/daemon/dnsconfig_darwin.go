//go:build darwin

package daemon

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/albertsko/sbxr/internal/platform/darwin/dnsconfig"
)

func systemDNSServers(ctx context.Context, name string) ([]netip.AddrPort, error) {
	config, err := dnsconfig.Read(ctx)
	if err != nil {
		return nil, fmt.Errorf("read macOS DNS configuration: %w", err)
	}

	return config.ServersFor(name), nil
}
