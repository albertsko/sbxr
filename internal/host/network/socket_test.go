package network

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

func socketPair(t *testing.T) (*os.File, *os.File) {
	t.Helper()

	descriptors, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}

	host := os.NewFile(uintptr(descriptors[0]), "host-unixgram")
	guest := os.NewFile(uintptr(descriptors[1]), "guest-unixgram")

	t.Cleanup(func() {
		_ = host.Close()
		_ = guest.Close()
	})

	return host, guest
}
