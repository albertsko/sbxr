package main

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func checkLocalBinding() error {
	device, err := os.Open("/dev/vsock")
	if err != nil {
		return err
	}
	defer device.Close()

	cid, err := unix.IoctlGetUint32(int(device.Fd()), unix.IOCTL_VM_SOCKETS_GET_LOCAL_CID)
	if err != nil {
		return err
	}
	if cid <= unix.VMADDR_CID_HOST {
		return fmt.Errorf("unexpected guest CID %d", cid)
	}
	var failures []error
	for _, local := range []uint32{unix.VMADDR_CID_LOCAL, cid} {
		for _, method := range []guestapi.Method{guestapi.MethodBindControl, guestapi.MethodClockSample, guestapi.MethodClockAdjust} {
			if err := expectBindingDenied(local, method); err != nil {
				failures = append(failures, fmt.Errorf("local %s on CID %d: %w", method, local, err))
			}
		}
	}
	return errors.Join(failures...)
}

func expectBindingDenied(cid uint32, method guestapi.Method) error {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("create vsock: %w", err)
	}
	file := os.NewFile(uintptr(fd), "local-binding-probe")
	defer file.Close()

	err = unix.Connect(fd, &unix.SockaddrVM{CID: cid, Port: guestapi.AgentPort})
	// A kernel connect timeout is distinct from a timeout after sending a request.
	if errors.Is(err, unix.ECONNREFUSED) || errors.Is(err, unix.ENODEV) ||
		errors.Is(err, unix.ENETUNREACH) || errors.Is(err, unix.ETIMEDOUT) {
		fmt.Printf("CID %d: no connection (%v)\n", cid, err)
		return nil
	}
	if err != nil {
		return fmt.Errorf("kernel connect: %w", err)
	}
	if err := guestapi.WriteFrame(file, guestapi.Hello{
		Version: guestapi.ProtocolVersion, Stream: guestapi.StreamControl,
	}); err != nil {
		return err
	}
	// Never supply a capability. The peer check must run before parameter validation.
	if err := guestapi.WriteFrame(file, guestapi.Request{
		ID: 1, Method: method, Params: []byte("{}"),
	}); err != nil {
		return err
	}
	var response guestapi.Response
	if err := guestapi.ReadFrame(file, &response); err != nil {
		return err
	}
	if response.ID != 1 || response.Error == nil || response.Error.Code != "forbidden" ||
		response.Error.Message != "physical host connection required" {
		return errors.New("local peer was not rejected by the host-origin check")
	}
	fmt.Printf("CID %d: agent denied binding\n", cid)
	return nil
}
