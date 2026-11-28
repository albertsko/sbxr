//go:build vm

package guestclient_test

import (
	"os"
	"testing"

	"github.com/albertsko/sbxr/internal/host/guestclient"
)

func TestVMInfo(t *testing.T) {
	t.Parallel()

	socketPath := os.Getenv("SBXR_VM_AGENT_SOCKET")
	if socketPath == "" {
		t.Fatal("SBXR_VM_AGENT_SOCKET must name the VMM-mapped agent.sock")
	}

	info, err := guestclient.New(socketPath).Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if info.BootID == "" || info.KernelRelease == "" || info.SystemdState == "" {
		t.Fatalf("incomplete guest info: %#v", info)
	}
}
