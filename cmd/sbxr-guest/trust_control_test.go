package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/guest/dockerproxy"
	"github.com/albertsko/sbxr/internal/guest/dockerproxy/trust"
	"github.com/albertsko/sbxr/internal/host/roots"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestServeErrorPreservesFailureDuringCancellation(t *testing.T) {
	t.Parallel()

	serveFailure := errors.New("serve failed")
	err := errors.Join(serveError(serveFailure), serveError(context.Canceled))

	if !errors.Is(err, serveFailure) {
		t.Fatalf("serve error = %v, want %v", err, serveFailure)
	}
}

func TestTrustControlUpdateAndShutdown(t *testing.T) {
	t.Parallel()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	runtimeDir, err := os.MkdirTemp(home, ".sbxr-trust-test-") //nolint:usetesting // Unix socket paths must stay below the platform limit.
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(runtimeDir); err != nil {
			t.Errorf("remove trust runtime: %v", err)
		}
	})

	imageSource := dockerproxy.NewImageSource("")

	t.Cleanup(func() {
		imageSource.Close()
	})

	manager, err := trust.New(trust.Options{
		StateDir:   filepath.Join(runtimeDir, "state"),
		MozillaPEM: roots.PEM(),
		Inspect:    imageSource.Inspect,
		Roots:      imageSource.Roots,
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close trust manager: %v", err)
		}
	})

	ctx, cancel := context.WithCancel(t.Context())

	listener, err := listenTrustControl(ctx, filepath.Join(runtimeDir, "trust.sock"))
	if err != nil {
		cancel()
		t.Fatal(err)
	}

	result := make(chan error, 1)
	go func() {
		result <- serveTrustControl(ctx, listener, manager)
	}()

	snapshot := guestapi.TrustSnapshot{
		Generation: 1,
		CAPEM:      roots.PEM(),
		Inject:     true,
	}

	params, err := json.Marshal(snapshot)
	if err != nil {
		cancel()
		t.Fatal(err)
	}

	response := callTrustControl(t, listener.Addr().String(), guestapi.Request{
		ID:     1,
		Method: guestapi.MethodTrustUpdate,
		Params: params,
	})
	if response.Error != nil {
		cancel()
		t.Fatalf("trust update error = %#v", response.Error)
	}

	var update guestapi.TrustUpdateResponse
	if err := json.Unmarshal(response.Result, &update); err != nil {
		cancel()
		t.Fatal(err)
	}

	if update.Generation != snapshot.Generation {
		cancel()
		t.Fatalf("updated generation = %d, want %d", update.Generation, snapshot.Generation)
	}

	idle, err := (&net.Dialer{}).DialContext(t.Context(), "unix", listener.Addr().String())
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	defer func() { _ = idle.Close() }()

	cancel()

	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("trust control did not stop with an idle connection")
	}
}

func callTrustControl(t *testing.T, path string, request guestapi.Request) guestapi.Response {
	t.Helper()

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	if err := guestapi.WriteFrame(conn, request); err != nil {
		t.Fatal(err)
	}

	var response guestapi.Response
	if err := guestapi.ReadFrame(conn, &response); err != nil {
		t.Fatal(err)
	}

	if response.ID != request.ID {
		t.Fatalf("response ID = %d, want %d", response.ID, request.ID)
	}

	return response
}

func TestTrustControlRejectsMissingReport(t *testing.T) {
	t.Parallel()

	imageSource := dockerproxy.NewImageSource("")

	t.Cleanup(func() {
		imageSource.Close()
	})

	manager, err := trust.New(trust.Options{
		StateDir:   t.TempDir(),
		MozillaPEM: roots.PEM(),
		Inspect:    imageSource.Inspect,
		Roots:      imageSource.Roots,
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close trust manager: %v", err)
		}
	})

	params, err := json.Marshal(guestapi.TrustReportRequest{ContainerID: "missing"})
	if err != nil {
		t.Fatal(err)
	}

	response := dispatchTrustRequest(t.Context(), guestapi.Request{
		ID:     1,
		Method: guestapi.MethodTrustReport,
		Params: params,
	}, manager)
	if response.Error == nil || response.Error.Code != "not_found" {
		t.Fatalf("missing report response = %#v", response)
	}
}
