package e2e

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	host "github.com/albertsko/sbxr/internal/host/runtime"
)

func TestDockerRelay(t *testing.T) {
	t.Parallel()

	cli := lifecycle(t, "docker")
	cli.run(t, 0, "config", "--docker")

	var config struct {
		Host string `json:"docker_host"`
	}

	if err := json.Unmarshal([]byte(cli.run(t, 0, "config", "--json")), &config); err != nil {
		t.Fatal(err)
	}

	endpoint, err := url.Parse(config.Host)
	if err != nil || endpoint.Scheme != "unix" || endpoint.Path != host.DockerPath(cli.root+"/state/sbxr", "docker") {
		t.Fatalf("unexpected relay URI %q", config.Host)
	}

	cli.run(t, 0, "start")
	checkDockerEcho(t, cli, endpoint.Path)
	cli.run(t, 0, "stop")

	var dialer net.Dialer

	dialer.Timeout = 5 * time.Second
	if conn, err := dialer.DialContext(t.Context(), "unix", endpoint.Path); err == nil {
		_ = conn.Close()

		t.Fatal("Docker relay accepted a connection after stop")
	}
}

func checkDockerEcho(t *testing.T, cli lifecycleCLI, path string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, cli.binary, execCommand, "--", probePath, "relay", "docker")
	cmd.Env, cmd.Stderr = cli.env, os.Stderr

	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	defer func() {
		if t.Failed() {
			cancel()
		}

		if err := cmd.Wait(); err != nil {
			t.Errorf("guest socket echo: %v", err)
		}
	}()

	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("guest socket readiness: %q, %v", line, err)
	}

	const message = "reply after EOF"

	conn := send(t, "unix", path, message)
	if err := conn.(*net.UnixConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}

	if got, err := io.ReadAll(io.LimitReader(conn, 1024)); err != nil || string(got) != message {
		t.Fatalf("Docker relay reply = %q, %v, want %q", got, err, message)
	}
}

func TestSSHRelay(t *testing.T) {
	t.Parallel()

	const name = "ssh"

	cli := lifecycle(t, name)
	path := cli.root + "/agent"
	cli.env = append(cli.env, "SSH_AUTH_SOCK="+path)
	cli.run(t, 1, "start", "--ssh-agent")

	listener, fingerprint := mockAgent(t, path)
	cli.run(t, 0, "start", "--ssh-agent")
	cli.probe(t, name, fingerprint, "relay", name)

	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}

	cli.probe(t, name, "unavailable", "relay", name)
	mockAgent(t, path)
	cli.probe(t, name, "unavailable", "relay", name)
	cli.run(t, 0, "stop")
	cli.run(t, 0, "start")
	cli.probe(t, name, "disabled", "relay", name)
}

func mockAgent(t *testing.T, path string) (net.Listener, string) {
	t.Helper()

	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}

	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}

	ring := agent.NewKeyring()
	if err := ring.Add(agent.AddedKey{PrivateKey: private}); err != nil {
		t.Fatal(err)
	}

	var config net.ListenConfig

	listener, err := config.Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = listener.Close() })

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}

			go func() {
				defer func() { _ = conn.Close() }()

				_ = agent.ServeAgent(ring, conn)
			}()
		}
	}()

	return listener, ssh.FingerprintSHA256(key)
}
