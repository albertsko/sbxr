package agent_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/albertsko/sbxr/internal/guest/agent"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestUnknownMethodReturnsErrorAndServerStaysAvailable(t *testing.T) {
	t.Parallel()

	dir, err := shortSocketDir()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove test socket directory: %v", err)
		}
	})

	socketPath := filepath.Join(dir, "agent.sock")

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		done <- agent.New(agent.DefaultConfig()).Serve(t.Context(), listener)
	}()

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}

	if err := guestapi.WriteFrame(conn, guestapi.Hello{
		Version: guestapi.ProtocolVersion,
		Stream:  guestapi.StreamControl,
	}); err != nil {
		t.Fatal(err)
	}

	params, err := json.Marshal(struct{}{})
	if err != nil {
		t.Fatal(err)
	}

	if err := guestapi.WriteFrame(conn, guestapi.Request{
		ID:     1,
		Method: "NotAMethod",
		Params: jsontext.Value(params),
	}); err != nil {
		t.Fatal(err)
	}

	var response guestapi.Response
	if err := guestapi.ReadFrame(conn, &response); err != nil {
		t.Fatal(err)
	}

	if response.Error == nil || response.Error.Code != "unknown_method" {
		t.Fatalf("unknown method response = %#v", response)
	}

	pingParams, err := json.Marshal(guestapi.PingRequest{})
	if err != nil {
		t.Fatal(err)
	}

	if err := guestapi.WriteFrame(conn, guestapi.Request{
		ID:     2,
		Method: guestapi.MethodPing,
		Params: jsontext.Value(pingParams),
	}); err != nil {
		t.Fatal(err)
	}

	var pingResponse guestapi.Response
	if err := guestapi.ReadFrame(conn, &pingResponse); err != nil {
		t.Fatal(err)
	}

	if pingResponse.ID != 2 || pingResponse.Error != nil {
		t.Fatalf("ping response = %#v", pingResponse)
	}

	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	_ = listener.Close()

	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func shortSocketDir() (string, error) {
	// t.TempDir includes the full test name, which can exceed the macOS unix-socket limit.
	dir, err := os.MkdirTemp("", "sbxr-agent-")
	if err != nil {
		return "", fmt.Errorf("create short socket directory: %w", err)
	}

	return dir, nil
}
