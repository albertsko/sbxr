package testnet

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/testclient"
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

	network.ClearHTTPSRequests()

	result, err := testclient.Run(
		ctx,
		clientOptions(
			testclient.ModeHTTPS,
			network.Addresses.HTTPS,
			strings.TrimSuffix(HTTPSName, "."),
			strings.TrimSuffix(HTTPSName, "."),
			network.CAPEM,
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	if result.Status != 200 {
		t.Fatalf("HTTPS status = %d, want 200", result.Status)
	}

	if err := network.WaitForHTTPSRequest(ctx); err != nil {
		t.Fatal(err)
	}

	if err := network.WaitForHTTPSClose(ctx); err != nil {
		t.Fatal(err)
	}
}
