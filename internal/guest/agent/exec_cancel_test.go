package agent

import (
	"encoding/json/v2"
	"testing"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestExecCancelIsIdempotent(t *testing.T) {
	t.Parallel()

	server := New(DefaultConfig())

	const id = "0123456789abcdef0123456789abcdef"

	calls := 0

	if !server.addExecSession(id, func() { calls++ }) {
		t.Fatal("session rejected")
	}

	for _, session := range []string{id, id, "abcdef0123456789abcdef0123456789"} {
		params, err := json.Marshal(guestapi.ExecCancelRequest{SessionID: session})
		if err != nil {
			t.Fatal(err)
		}

		response := server.dispatch(
			t.Context(),
			guestapi.Request{ID: 1, Method: guestapi.MethodExecCancel, Params: params},
		)
		if response.Error != nil {
			t.Fatalf("cancel: %+v", response.Error)
		}
	}

	if calls != 1 {
		t.Fatalf("cancel callbacks: %d", calls)
	}

	const finished = "11111111111111111111111111111111"
	if !server.addExecSession(finished, func() { t.Error("finished session cancelled") }) {
		t.Fatal("finished session rejected")
	}

	server.finishExecSession(finished)

	finishedParams, err := json.Marshal(guestapi.ExecCancelRequest{SessionID: finished})
	if err != nil {
		t.Fatal(err)
	}

	finishedResponse := server.dispatch(
		t.Context(),
		guestapi.Request{ID: 3, Method: guestapi.MethodExecCancel, Params: finishedParams},
	)
	if finishedResponse.Error != nil {
		t.Fatalf("finished cancel: %+v", finishedResponse.Error)
	}

	server.removeExecSession(id)

	params, err := json.Marshal(guestapi.ExecCancelRequest{SessionID: id})
	if err != nil {
		t.Fatal(err)
	}

	response := server.dispatch(t.Context(), guestapi.Request{ID: 2, Method: guestapi.MethodExecCancel, Params: params})
	if response.Error != nil || calls != 1 {
		t.Fatalf("finished session: %+v, callbacks %d", response.Error, calls)
	}
}
