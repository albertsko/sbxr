//go:build vsock

package agent

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"testing"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
	"golang.org/x/sys/unix"
)

func TestVSockLoopbackInfo(t *testing.T) {
	t.Parallel()

	listener, err := ListenVSock(guestapi.AgentPort)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())

	done := make(chan error, 1)
	go func() {
		done <- New(DefaultConfig()).Serve(ctx, listener)
	}()

	t.Cleanup(func() {
		cancel()

		if err := <-done; err != nil {
			t.Errorf("serve guest agent: %v", err)
		}
	})

	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}

	file := os.NewFile(uintptr(fd), "vsock-loopback")

	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Errorf("close vsock loopback: %v", err)
		}
	})

	if err := unix.Connect(fd, &unix.SockaddrVM{
		CID:   unix.VMADDR_CID_LOCAL,
		Port:  guestapi.AgentPort,
		Flags: 0,
	}); err != nil {
		t.Fatal(err)
	}

	if err := guestapi.WriteFrame(file, guestapi.Hello{
		Version: guestapi.ProtocolVersion,
		Stream:  guestapi.StreamControl,
		Shell:   nil,
	}); err != nil {
		t.Fatal(err)
	}

	params, err := json.Marshal(guestapi.InfoRequest{})
	if err != nil {
		t.Fatal(err)
	}

	if err := guestapi.WriteFrame(file, guestapi.Request{
		ID:     1,
		Method: guestapi.MethodInfo,
		Params: jsontext.Value(params),
	}); err != nil {
		t.Fatal(err)
	}

	var response guestapi.Response
	if err := guestapi.ReadFrame(file, &response); err != nil {
		t.Fatal(err)
	}

	if response.Error != nil {
		t.Fatalf("Info error = %s: %s", response.Error.Code, response.Error.Message)
	}

	var info guestapi.InfoResponse
	if err := json.Unmarshal(response.Result, &info, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}

	if info.BootID == "" || info.KernelRelease == "" || info.SystemdState == "" {
		t.Fatalf("incomplete Info response: %#v", info)
	}
}
