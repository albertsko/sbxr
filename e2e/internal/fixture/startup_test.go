package fixture

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestObserveStartupWithoutDiskAccess(t *testing.T) {
	t.Parallel()
	//nolint:usetesting // macOS Unix sockets require a short path.
	root, err := os.MkdirTemp("/tmp", "sx-observe-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)

	socket := filepath.Join(root, "ctl.sock")

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	if err := WaitForControl(t.Context(), socket); err != nil {
		t.Fatalf("observe host without disk ownership: %v", err)
	}
}
