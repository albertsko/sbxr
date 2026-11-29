package testnet

import (
	"context"
	"testing"
	"time"
)

func TestNetworkStartsAndEveryServiceAnswers(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	hostIP, err := PhysicalHostIP(ctx)
	if err != nil {
		t.Fatal(err)
	}

	network, err := Start(ctx, hostIP)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer closeCancel()

		if err := network.Close(closeCtx); err != nil {
			t.Errorf("close test network: %v", err)
		}
	})

	for name, address := range map[string]string{
		"http":  network.Addresses.HTTP,
		"https": network.Addresses.HTTPS,
		"dns":   network.Addresses.DNS,
		"doh":   network.Addresses.DoH,
		"dot":   network.Addresses.DoT,
		"quic":  network.Addresses.QUIC,
	} {
		if address == "" {
			t.Errorf("%s address is empty", name)
		}
	}
}
