package e2e

import (
	"bufio"
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestNetworkPublishedPortsWithoutEgress(t *testing.T) {
	t.Parallel()

	cli := lifecycle(t, "network")
	tcp, udp := loopbackAddresses(t)
	cli.run(t, 0, configCommand, "network", "--egress", "none", "-p", tcp+":8080/tcp", "-p", udp+":8081/udp")
	cli.run(t, 0, "start", "network")

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, cli.binary, execCommand, "network", "--", probePath, "network", "echo")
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
			t.Errorf("guest echo server: %v", err)
		}
	}()

	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("guest echo server readiness: %q, %v", line, err)
	}

	checkTCP(t, tcp)
	checkUDP(t, udp)
}

func loopbackAddresses(t *testing.T) (string, string) {
	t.Helper()

	var config net.ListenConfig

	tcp, err := config.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()

	udp, err := config.ListenPacket(t.Context(), "udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()

	return tcp.Addr().String(), udp.LocalAddr().String()
}

func send(t *testing.T, network, address, message string) net.Conn {
	t.Helper()

	dialer := net.Dialer{Timeout: 5 * time.Second}

	conn, err := dialer.DialContext(t.Context(), network, address)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	if _, err := io.WriteString(conn, message); err != nil {
		t.Fatal(err)
	}

	return conn
}

func checkTCP(t *testing.T, address string) {
	t.Helper()

	const message = "reply after EOF"

	conn := send(t, "tcp4", address, message)
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}

	if got, err := io.ReadAll(io.LimitReader(conn, 1024)); err != nil || string(got) != message {
		t.Fatalf("TCP reply = %q, %v, want %q", got, err, message)
	}
}

func checkUDP(t *testing.T, address string) {
	t.Helper()

	messages := []string{"first", "second"}
	clients := []net.Conn{send(t, "udp4", address, messages[0]), send(t, "udp4", address, messages[1])}

	for i, client := range clients {
		var buf [1024]byte

		n, err := client.Read(buf[:])
		if err != nil || string(buf[:n]) != messages[i] {
			t.Fatalf("UDP reply = %q, %v, want %q", buf[:n], err, messages[i])
		}
	}
}
