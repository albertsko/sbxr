package runtime

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/proto"
)

func TestRejectedGreetingDoesNotStopOwner(t *testing.T) {
	t.Parallel()

	dir := endpointDir(t.TempDir())
	if err := ensurePrivate(dir); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)

	path := filepath.Join(dir, "test.sock")

	listener, err := listen(path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	guests := make(chan net.Conn)

	done := make(chan error, 1)
	go func() { done <- supplyGuests(t.Context(), listener, "boot", guests) }()

	for _, token := range []string{"wrong", "boot"} {
		var d net.Dialer

		client, err := d.DialContext(t.Context(), "unix", path)
		if err != nil {
			t.Fatal(err)
		}

		if err := json.NewEncoder(client).Encode(proto.Hello{Token: token, Disk: true}); err != nil {
			t.Fatal(err)
		}

		client.Close()
	}

	select {
	case err := <-done:
		t.Fatalf("rejected connection terminated the owner: %v", err)
	case conn := <-guests:
		conn.Close()
	case <-time.After(time.Second):
		t.Fatal("authenticated connection not delivered")
	}
}
