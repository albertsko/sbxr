package network

import (
	"context"
	"fmt"
	"net/netip"
)

func hostResolvers(ctx context.Context, name string) ([]netip.AddrPort, error) {
	config, err := readSysDNS(ctx)
	if err != nil {
		return nil, fmt.Errorf("read host DNS: %w", err)
	}

	scope, _ := matchedScope(config, name)

	return scope.Servers, nil
}
