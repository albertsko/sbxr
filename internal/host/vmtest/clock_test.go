//go:build vm

package vmtest

import (
	"context"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestGuestClockCorrection(t *testing.T) { //nolint:paralleltest // One VM owns the virtualization resources.
	env := loadEnvironment(t)
	vm := startVM(t, env, vmOptions{
		name: "clock", dataPath: createDataDisk(t, shortVMTempDir(t), "data.ext4"), cmdline: dataInitCmdline,
	})

	info := waitForGuest(t, vm)
	defer shutdownVM(t, vm)

	token := guestclient.NewControlToken()
	if err := vm.client.BindControl(t.Context(), info.BootID, token); err != nil {
		t.Fatal(err)
	}

	checkClockAuthorization(t, vm.agentSocket, info.BootID, token)

	for _, skew := range []time.Duration{-time.Minute, time.Minute} {
		requireGuestCommand(t, vm, fmt.Sprintf("date -s @%d", time.Now().Add(skew).Unix()))

		sample, err := vm.client.ClockSample(t.Context(), info.BootID, token)
		if err != nil || time.Since(sample).Abs() < time.Minute/2 {
			t.Fatalf("failed to establish guest skew %v: sample %s, error %v", skew, sample, err)
		}

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		err = vm.client.SyncClock(ctx, info.BootID, token)

		cancel()

		if err != nil {
			t.Fatal(err)
		}

		sample, err = vm.client.ClockSample(t.Context(), info.BootID, token)
		if err != nil || time.Since(sample).Abs() > time.Second {
			t.Fatalf("guest skew after correcting %v: sample %s, error %v", skew, sample, err)
		}
	}
}

func checkClockAuthorization(t *testing.T, socket, bootID string, token [32]byte) {
	t.Helper()

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	if err := guestapi.WriteFrame(
		conn,
		guestapi.Hello{Version: guestapi.ProtocolVersion, Stream: guestapi.StreamControl},
	); err != nil {
		t.Fatal(err)
	}

	nonce := guestclient.NewControlToken()
	key := hex.EncodeToString(token[:])
	result := clockCall(t, conn, 1, guestapi.MethodClockSample, guestapi.ClockSampleRequest{
		BootID: bootID, Token: key, Nonce: hex.EncodeToString(nonce[:]),
	}, "")

	var sample guestapi.ClockSampleResponse
	if err := json.Unmarshal(result.Result, &sample); err != nil {
		t.Fatal(err)
	}

	params := guestapi.ClockAdjustRequest{
		BootID: "stale-boot", Token: key, Challenge: sample.Challenge, HostUnixNano: time.Now().UnixNano(),
	}
	clockCall(t, conn, 2, guestapi.MethodClockAdjust, params, "forbidden")

	params.BootID = bootID
	params.Token = hex.EncodeToString(nonce[:])
	clockCall(t, conn, 3, guestapi.MethodClockAdjust, params, "forbidden")

	params.Token = key
	clockCall(t, conn, 4, guestapi.MethodClockAdjust, params, "")
	clockCall(t, conn, 5, guestapi.MethodClockAdjust, params, "invalid_request")
}

func clockCall(
	t *testing.T,
	conn net.Conn,
	id uint64,
	method guestapi.Method,
	params any,
	wantError string,
) guestapi.Response {
	t.Helper()

	body, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}

	if err := guestapi.WriteFrame(conn, guestapi.Request{ID: id, Method: method, Params: body}); err != nil {
		t.Fatal(err)
	}

	var response guestapi.Response
	if err := guestapi.ReadFrame(conn, &response); err != nil {
		t.Fatal(err)
	}

	var code string
	if response.Error != nil {
		code = response.Error.Code
	}

	if response.ID != id || code != wantError {
		t.Fatalf("%s: response ID %d, code %q, want %d, %q", method, response.ID, code, id, wantError)
	}

	return response
}
