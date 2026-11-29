package resolver

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"time"

	"github.com/miekg/dns"
)

const defaultExchangeTimeout = 2 * time.Second

type wireAdapter struct {
	udp dns.Client
	tcp dns.Client
}

func newWireAdapter() wireAdapter {
	dialer := new(net.Dialer)
	dialer.Timeout = defaultExchangeTimeout

	var udp dns.Client

	udp.Net = "udp"
	udp.Timeout = defaultExchangeTimeout
	udp.Dialer = dialer

	var tcp dns.Client

	tcp.Net = "tcp"
	tcp.Timeout = defaultExchangeTimeout
	tcp.Dialer = dialer

	return wireAdapter{
		udp: udp,
		tcp: tcp,
	}
}

func (a wireAdapter) exchange(
	ctx context.Context,
	request *dns.Msg,
	upstream netip.AddrPort,
) (*dns.Msg, error) {
	address := upstream.String()

	response, _, err := a.udp.ExchangeContext(ctx, request, address)
	if err != nil {
		return nil, fmt.Errorf("UDP exchange: %w", err)
	}

	if !response.Truncated {
		return response, nil
	}

	response, _, err = a.tcp.ExchangeContext(ctx, request, address)
	if err != nil {
		return nil, fmt.Errorf("TCP retry after truncated UDP response: %w", err)
	}

	return response, nil
}
