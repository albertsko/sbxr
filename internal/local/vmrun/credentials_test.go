package vmrun

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
	"github.com/albertsko/sbxr/internal/vm"
)

const (
	credentialLoopback = "127.0.0.1"
	credentialTCP      = "tcp"
)

func TestInitializeGuestKeepsCredentialPolicyOnHost(t *testing.T) {
	t.Parallel()
	socket := filepath.Join(shortRunDir(t), "agent.sock")

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	received := make(chan proto.Initialize, 1)
	done := make(chan error, 1)

	go func() {
		for range 2 {
			conn, err := listener.Accept()
			if err != nil {
				done <- err
				return
			}

			var (
				hello guestapi.Hello
				req   guestapi.Request
			)
			if err = guestapi.ReadFrame(conn, &hello); err == nil {
				err = guestapi.ReadFrame(conn, &req)
			}

			if err != nil {
				_ = conn.Close()

				done <- err

				return
			}

			result := []byte(`{"message":"pong"}`)

			if req.Method == proto.WorkloadInitialize {
				var init proto.Initialize
				if err = json.Unmarshal(req.Params, &init); err != nil {
					_ = conn.Close()

					done <- err

					return
				}

				received <- init

				result = []byte(`{"state":"running","workload":"none"}`)
			}

			err = guestapi.WriteFrame(conn, guestapi.Response{ID: req.ID, Result: result})
			_ = conn.Close()

			if err != nil {
				done <- err
				return
			}
		}

		done <- nil
	}()

	cfg := vm.DefaultConfig(
		vm.Image{Ref: "policy-fixture", Digest: "sha256:" + strings.Repeat("a", 64)},
		runtime.GOARCH,
	)
	cfg.Credentials = []vm.Credential{{Host: "private.example", Secret: "host-only-name", Template: "Bearer {secret}"}}
	ca := []byte("public CA payload")

	_, err = initializeGuest(t.Context(), guestclient.New(socket), "demo", cfg, ca, socket)
	if err != nil {
		t.Fatal(err)
	}

	if err = <-done; err != nil {
		t.Fatal(err)
	}

	init := <-received

	var guestConfig vm.Config
	if err = json.Unmarshal(init.Config, &guestConfig); err != nil {
		t.Fatal(err)
	}

	if len(guestConfig.Credentials) != 0 {
		t.Fatal("guest initialization leaked credential rules")
	}

	if !bytes.Equal(init.CAPEM, ca) {
		t.Fatal("guest did not receive public CA")
	}

	if len(cfg.Credentials) != 1 || cfg.Credentials[0].Secret != "host-only-name" {
		t.Fatal("host config was mutated")
	}
}

func TestCredentialNetworkStartupResources(t *testing.T) {
	t.Parallel()

	cfg := vm.Config{Egress: vm.Egress{Mode: "all"}, DNS: vm.DNS{Mode: "cloudflare"}}
	// A nonexistent backend must not be opened for a no-rule VM.
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}

	network, closeNetwork, err := startNetwork(t.Context(), blocked, cfg)
	if err != nil {
		t.Fatal(err)
	}

	closeNetwork()
	closeNetwork()

	if _, err := network.Guest.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("guest descriptor remained open: %v", err)
	}

	cfg.Credentials = []vm.Credential{{Host: "missing.example", Secret: "not-created"}}

	network, closeNetwork, err = startNetwork(t.Context(), filepath.Join(t.TempDir(), "state"), cfg)
	if err != nil {
		t.Fatalf("missing secret prevented boot: %v", err)
	}

	if len(network.CAPEM()) == 0 {
		t.Error("credential network has no CA")
	}

	closeNetwork()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	freePort := listener.Addr().(*net.TCPAddr).Port
	defer listener.Close()

	occupied, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	// Publish binds the free port first, then must release it when the second bind fails.
	cfg.Ports = []vm.Port{
		{HostAddr: credentialLoopback, HostPort: uint16(freePort), GuestPort: 80, Proto: credentialTCP},
		{
			HostAddr:  credentialLoopback,
			HostPort:  uint16(occupied.Addr().(*net.TCPAddr).Port),
			GuestPort: 81,
			Proto:     credentialTCP,
		},
	}
	_ = listener.Close()

	if _, release, err := startNetwork(t.Context(), filepath.Join(t.TempDir(), "state"), cfg); err == nil {
		release()
		t.Fatal("occupied publication succeeded")
	}

	rebound, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", listener.Addr().String())
	if err != nil {
		t.Fatalf("failed startup retained first listener: %v", err)
	}

	_ = rebound.Close()
}
