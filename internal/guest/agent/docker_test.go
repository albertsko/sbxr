package agent

import (
	"context"
	"encoding/json/v2"
	"testing"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestDockerControlCancellation(t *testing.T) {
	t.Parallel()

	server := New(DefaultConfig())

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	const id = "0123456789abcdef0123456789abcdef"

	server.dockerSessions[id] = cancel

	params, err := json.Marshal(guestapi.DockerSessionRequest{SessionID: id})
	if err != nil {
		t.Fatal(err)
	}

	response := server.dispatch(
		t.Context(),
		guestapi.Request{ID: 1, Method: guestapi.MethodDockerCancel, Params: params},
	)
	if response.Error != nil {
		t.Fatalf("cancel Docker stream: %+v", response.Error)
	}

	select {
	case <-ctx.Done():
	default:
		t.Fatal("control cancellation left Docker stream active")
	}

	response = server.dispatch(
		t.Context(),
		guestapi.Request{ID: 2, Method: guestapi.MethodDockerCancel, Params: params},
	)
	if response.Error != nil {
		t.Fatalf("repeated cancellation: %+v", response.Error)
	}
}
