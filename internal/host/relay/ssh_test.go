package relay

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/crypto/ssh/agent"
)

func sshDir(t *testing.T) string {
	t.Helper()

	dir, err := os.MkdirTemp("", "s") //nolint:usetesting // Keep socket paths below Darwin's Unix address limit.
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	return dir
}

func sshListener(t *testing.T, path string) *net.UnixListener {
	t.Helper()

	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = l.Close() })

	return l
}

func mockAgent(t *testing.T, path string) agent.Agent {
	t.Helper()

	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	var identity agent.AddedKey

	identity.PrivateKey = key
	ring := agent.NewKeyring()

	if err := ring.Add(identity); err != nil {
		t.Fatal(err)
	}

	l := sshListener(t, path)

	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}

			go func() {
				defer func() { _ = conn.Close() }()

				_ = agent.ServeAgent(ring, conn)
			}()
		}
	}()

	return ring
}

func sshClient(t *testing.T, path, token string) agent.ExtendedAgent {
	t.Helper()

	var dialer net.Dialer

	conn, err := dialer.DialContext(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	if _, err := conn.Write([]byte(token)); err != nil {
		t.Fatal(err)
	}

	return agent.NewClient(conn)
}

func TestSSH(t *testing.T) {
	t.Parallel()

	dir := sshDir(t)
	path := filepath.Join(dir, "a")
	socket := filepath.Join(dir, "s")
	ring := mockAgent(t, path)

	if err := CheckAgent(path); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	if err := SSH(ctx, sshListener(t, socket), "boot", path); err != nil {
		t.Fatal(err)
	}

	if _, err := sshClient(t, socket, "nope").List(); err == nil {
		t.Fatal("accepted wrong token")
	}

	client := sshClient(t, socket, "boot")

	keys, err := client.List()
	if err != nil || len(keys) != 1 {
		t.Fatalf("list: %v, %v", keys, err)
	}

	if client.RemoveAll() == nil || client.Lock([]byte("pass")) == nil {
		t.Fatal("guest could change the host agent")
	}

	data := []byte("challenge")

	sig, err := client.Sign(keys[0], data)
	if err != nil {
		t.Fatal(err)
	}

	signers, err := ring.Signers()
	if err != nil || len(signers) != 1 {
		t.Fatalf("host keys: %v, %v", signers, err)
	}

	if err := signers[0].PublicKey().Verify(data, sig); err != nil {
		t.Fatal(err)
	}

	cancel()

	if _, err := client.List(); err == nil {
		t.Fatal("agent still available after cancellation")
	}
}

func TestSSHReplacement(t *testing.T) {
	t.Parallel()

	dir := sshDir(t)
	path := filepath.Join(dir, "a")
	socket := filepath.Join(dir, "s")

	mockAgent(t, path)

	if err := SSH(t.Context(), sshListener(t, socket), "boot", path); err != nil {
		t.Fatal(err)
	}

	client := sshClient(t, socket, "boot")

	keys, err := client.List()
	if err != nil || len(keys) != 1 {
		t.Fatalf("list: %v, %v", keys, err)
	}

	if err := os.Rename(path, filepath.Join(dir, "old")); err != nil {
		t.Fatal(err)
	}

	if _, err := client.Sign(keys[0], []byte("challenge")); err == nil {
		t.Fatal("signed after agent disappeared")
	}

	mockAgent(t, path)

	if _, err := sshClient(t, socket, "boot").List(); err == nil {
		t.Fatal("switched agents")
	}
}

func TestSSHRejectsInvalidAgent(t *testing.T) {
	t.Parallel()

	dir := sshDir(t)
	path := filepath.Join(dir, "a")

	if CheckAgent("") == nil || CheckAgent(dir) == nil || CheckAgent(path) == nil {
		t.Fatal("accepted missing or non-socket agent")
	}

	l := sshListener(t, path)

	go func() {
		if c, err := l.Accept(); err == nil {
			_ = c.Close()
		}
	}()

	if SSH(t.Context(), sshListener(t, filepath.Join(dir, "s")), "boot", path) == nil {
		t.Fatal("accepted socket without agent protocol")
	}
}
