package unixpeer

import (
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestCredentials(t *testing.T) {
	const socketEnv = "SBXR_PEER_TEST_SOCKET"
	if path := os.Getenv(socketEnv); path != "" {
		conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()

		if _, err := io.Copy(io.Discard, conn); err != nil {
			t.Fatal(err)
		}

		return
	}

	t.Parallel()

	//nolint:usetesting // Keep the socket path below the macOS length limit.
	dir, err := os.MkdirTemp("/tmp", "sbxr-peer-")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	path := filepath.Join(dir, "peer.sock")

	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = listener.Close() }()

	if err := listener.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCredentials$")

	child.Env = append(os.Environ(), socketEnv+"="+path)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })

	conn, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = conn.Close() }()

	peer, err := Credentials(conn)
	if err != nil {
		t.Fatal(err)
	}

	if peer.UID != uint32(os.Getuid()) || peer.PID != child.Process.Pid {
		t.Fatalf("peer = %+v, want UID %d and child PID %d", peer, os.Getuid(), child.Process.Pid)
	}
}

func TestCredentialsInvalidSocket(t *testing.T) {
	t.Parallel()

	conn := &net.UnixConn{}
	if _, err := Credentials(conn); err == nil {
		t.Fatal("credentials on invalid socket succeeded")
	}
}
