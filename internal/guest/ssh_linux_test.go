package guest

import (
	"io"
	"net"
	"testing"
	"time"
)

func TestSSHBridge(t *testing.T) {
	t.Parallel()

	client, local := net.Pipe()
	owner, remote := net.Pipe()

	defer func() { _ = client.Close() }()
	defer func() { _ = owner.Close() }()

	deadline := time.Now().Add(5 * time.Second)
	_ = client.SetDeadline(deadline)
	_ = owner.SetDeadline(deadline)

	go func() {
		defer func() { _ = local.Close() }()
		defer func() { _ = remote.Close() }()

		bridgeSSH(local, remote, "boot")
	}()

	go func() {
		_, _ = io.WriteString(client, "request")
	}()

	request := make([]byte, len("bootrequest"))
	if _, err := io.ReadFull(owner, request); err != nil || string(request) != "bootrequest" {
		t.Fatalf("owner received %q: %v", request, err)
	}

	if _, err := io.WriteString(owner, "reply"); err != nil {
		t.Fatal(err)
	}

	_ = owner.Close()

	reply, err := io.ReadAll(client)
	if err != nil || string(reply) != "reply" {
		t.Fatalf("client received %q: %v", reply, err)
	}
}
