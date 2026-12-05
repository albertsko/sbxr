package agent

import (
	"encoding/json/v2"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestSystemdShutdownAction(t *testing.T) {
	t.Parallel()

	tests := []struct {
		goarch string
		want   string
	}{
		{goarch: "amd64", want: "reboot"},
		{goarch: "arm64", want: "poweroff"},
	}

	for _, tt := range tests {
		t.Run(tt.goarch, func(t *testing.T) {
			t.Parallel()

			if got := systemdShutdownAction(tt.goarch); got != tt.want {
				t.Errorf("systemdShutdownAction(%q) = %q, want %q", tt.goarch, got, tt.want)
			}
		})
	}
}

func TestShutdownDispatchAcknowledgesBeforeSystemctl(t *testing.T) {
	t.Parallel()

	params, err := json.Marshal(guestapi.ShutdownRequest{})
	if err != nil {
		t.Fatal(err)
	}

	server := New(Config{
		Logger:          nil,
		MaxConnections:  0,
		BootIDPath:      "",
		DockerSocket:    "",
		Shell:           "",
		Systemctl:       filepath.Join(t.TempDir(), "must-not-run"),
		InformationWait: 0,
	})

	response := server.dispatch(t.Context(), guestapi.Request{
		ID:     1,
		Method: guestapi.MethodShutdown,
		Params: params,
	})
	if response.Error != nil {
		t.Fatalf("shutdown response error = %#v", response.Error)
	}

	var result guestapi.ShutdownResponse
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatal(err)
	}

	if !result.Accepted {
		t.Fatal("shutdown response is not accepted")
	}
}

func TestTrustDispatchUsesGuestControlSocket(t *testing.T) {
	t.Parallel()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	//nolint:usetesting // Unix socket paths must stay below the platform limit.
	root, err := os.MkdirTemp(
		home,
		".sbxr-agent-trust-test-",
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Errorf("remove trust test directory: %v", err)
		}
	})

	socketPath := filepath.Join(root, "trust.sock")

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = listener.Close() })

	backendResult := make(chan error, 1)

	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			backendResult <- fmt.Errorf("accept trust request: %w", acceptErr)

			return
		}
		defer func() { _ = conn.Close() }()

		var request guestapi.Request
		if readErr := guestapi.ReadFrame(conn, &request); readErr != nil {
			backendResult <- fmt.Errorf("read trust request: %w", readErr)

			return
		}

		result, marshalErr := json.Marshal(guestapi.TrustUpdateResponse{
			Generation:        7,
			RestartContainers: []string{"container-id"},
		})
		if marshalErr != nil {
			backendResult <- fmt.Errorf("marshal trust response: %w", marshalErr)

			return
		}

		backendResult <- guestapi.WriteFrame(conn, guestapi.Response{
			ID:     request.ID,
			Result: result,
			Error:  nil,
		})
	}()

	server := New(Config{
		Logger:          nil,
		MaxConnections:  0,
		BootIDPath:      "",
		DockerSocket:    "",
		TrustSocket:     socketPath,
		Shell:           "",
		Systemctl:       "",
		InformationWait: 0,
		TrustWait:       time.Second,
	})

	params, err := json.Marshal(guestapi.TrustSnapshot{
		Generation: 7,
		CAPEM:      []byte("public-test-data"),
		Inject:     true,
	})
	if err != nil {
		t.Fatal(err)
	}

	response := server.dispatch(t.Context(), guestapi.Request{
		ID:     42,
		Method: guestapi.MethodTrustUpdate,
		Params: params,
	})
	if response.Error != nil {
		t.Fatalf("trust response error = %#v", response.Error)
	}

	var result guestapi.TrustUpdateResponse
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatal(err)
	}

	if result.Generation != 7 || len(result.RestartContainers) != 1 {
		t.Fatalf("trust response = %#v", result)
	}

	if err := <-backendResult; err != nil {
		t.Fatal(err)
	}
}
