package guest

import (
	"bytes"
	"encoding/json"
	"net"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/proto"
)

type streamClient struct {
	net.Conn
	dec  *json.Decoder
	done chan struct{}
}

func startStream(t *testing.T, mode proto.Frame, args ...string) *streamClient {
	t.Helper()

	owner, guest := net.Pipe()

	t.Cleanup(func() { owner.Close() })

	if err := owner.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	c := &streamClient{Conn: owner, dec: json.NewDecoder(owner), done: make(chan struct{})}
	dir := t.TempDir()

	go func() {
		defer close(c.done)

		conn := &sessionConn{ReadWriteCloser: guest}

		req, err := handshake(conn, proto.Hello{})
		if err != nil {
			guest.Close()

			return
		}

		s := supervisor{defaults: profile{dir: dir, env: []string{"PATH=/bin:/usr/bin", "IMAGE=value"}}}
		s.stream(conn, req.Args)
	}()

	var hello proto.Hello
	if err := c.dec.Decode(&hello); err != nil {
		t.Fatal(err)
	}

	// Both lines may arrive in the handshake decoder's first read.
	var buf bytes.Buffer

	enc := json.NewEncoder(&buf)
	enc.Encode(proto.Request{Op: proto.OpStream, Args: args})
	enc.Encode(mode)

	if _, err := owner.Write(buf.Bytes()); err != nil {
		t.Fatal(err)
	}

	return c
}

func (c *streamClient) send(t *testing.T, frame proto.Frame) {
	t.Helper()

	if err := json.NewEncoder(c).Encode(frame); err != nil {
		t.Fatal(err)
	}
}

func (c *streamClient) receive(t *testing.T) proto.Frame {
	t.Helper()

	var f proto.Frame
	if err := c.dec.Decode(&f); err != nil {
		t.Fatal(err)
	}

	return f
}

func TestStreamPipe(t *testing.T) {
	t.Parallel()

	c := startStream(t, proto.Frame{Kind: pipeMode}, "sh", "-c", `cat; printf '%s' "$IMAGE $1" >&2; exit 42`, "sh", "* $HOME")
	data := []byte{0xff, 0, '\n'}
	c.send(t, proto.Frame{Kind: stdinFrame, Data: data})

	if f := c.receive(t); f.Kind != stdoutFrame || !bytes.Equal(f.Data, data) {
		t.Fatalf("stdout before EOF: %+v", f)
	}

	c.send(t, proto.Frame{Kind: "eof"})

	if f := c.receive(t); f.Kind != "stderr" || string(f.Data) != "value * $HOME" {
		t.Fatalf("stderr: %+v", f)
	}

	if f := c.receive(t); f.Kind != exitFrame || f.Code != 42 {
		t.Fatalf("exit: %+v", f)
	}
}

func TestStreamTerminal(t *testing.T) {
	t.Parallel()

	c := startStream(t, proto.Frame{Kind: "tty", Width: 80, Height: 24}, "sh", "-c", "stty size; read -r line; stty size >&2")

	if f := c.receive(t); f.Kind != stdoutFrame || string(f.Data) != "24 80\r\n" {
		t.Fatalf("initial size: %+v", f)
	}

	c.send(t, proto.Frame{Kind: "resize", Width: 100, Height: 30})
	c.send(t, proto.Frame{Kind: stdinFrame, Data: []byte("\n")})

	var output strings.Builder

	for {
		f := c.receive(t)
		if f.Kind == exitFrame {
			if f.Code != 0 || !strings.Contains(output.String(), "30 100\r\n") {
				t.Fatalf("exit %d, output %q", f.Code, output.String())
			}

			return
		}

		if f.Kind != stdoutFrame {
			t.Fatalf("unexpected frame: %+v", f)
		}

		output.Write(f.Data)
	}
}

func TestStreamSignalAfterEOF(t *testing.T) {
	t.Parallel()

	c := startStream(t, proto.Frame{Kind: pipeMode}, "sh", "-c", "cat; echo ready; exec sleep 30")
	c.send(t, proto.Frame{Kind: "eof"})

	if f := c.receive(t); string(f.Data) != "ready\n" {
		t.Fatalf("expected ready: %+v", f)
	}

	c.send(t, proto.Frame{Kind: "signal", Code: int(syscall.SIGTERM)})

	if f := c.receive(t); f.Kind != exitFrame || f.Code != 128+int(syscall.SIGTERM) {
		t.Fatalf("exit: %+v", f)
	}
}

func TestStreamDisconnect(t *testing.T) {
	t.Parallel()

	c := startStream(t, proto.Frame{Kind: pipeMode}, "sh", "-c", "echo ready; exec sleep 30")
	if f := c.receive(t); string(f.Data) != "ready\n" {
		t.Fatalf("expected ready: %+v", f)
	}

	c.send(t, proto.Frame{Kind: stdinFrame, Data: make([]byte, 1<<20)})
	c.Close()

	select {
	case <-c.done:
	case <-time.After(3 * time.Second):
		t.Fatal("command survived disconnect")
	}
}
