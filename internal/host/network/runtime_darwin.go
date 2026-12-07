package network

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/albertsko/sbxr/internal/platform/darwin/dnsconfig"
)

func hostResolvers(ctx context.Context, name string) ([]netip.AddrPort, error) {
	config, err := dnsconfig.Read(ctx)
	if err != nil {
		return nil, fmt.Errorf("read host DNS: %w", err)
	}

	return config.ServersFor(name), nil
}
