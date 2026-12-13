package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"reflect"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"golang.org/x/term"

	"github.com/albertsko/sbxr/internal/proto"
)

func connect(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()

	client, guest := net.Pipe()

	t.Cleanup(func() { guest.Close() })

	if err := guest.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	return client, guest
}

func read[T any](t *testing.T, dec *json.Decoder) T {
	t.Helper()

	var value T
	if err := dec.Decode(&value); err != nil {
		t.Fatal(err)
	}

	return value
}

func TestPipe(t *testing.T) {
	t.Parallel()

	client, guest := connect(t)
	args := []string{"command", "", "two words", "$VAR"}
	input := bytes.Repeat([]byte{0, 0xff, '\n'}, 30000)

	var out, diag bytes.Buffer

	done := make(chan error, 1)

	var code int

	go func() {
		var err error

		code, err = Run(t.Context(), client, args, bytes.NewReader(input), &out, &diag)
		done <- err
	}()

	dec := json.NewDecoder(guest)

	request := read[proto.Request](t, dec)
	if request.Op != proto.OpStream || !reflect.DeepEqual(request.Args, args) {
		t.Fatalf("request: %+v", request)
	}

	if mode := read[proto.Frame](t, dec); mode.Kind != "pipe" {
		t.Fatalf("mode: %+v", mode)
	}

	var got bytes.Buffer

	for {
		frame := read[proto.Frame](t, dec)
		if frame.Kind == "eof" {
			break
		}

		if frame.Kind != "stdin" {
			t.Fatalf("unexpected frame: %s", frame.Kind)
		}

		got.Write(frame.Data)
	}

	if !bytes.Equal(got.Bytes(), input) {
		t.Fatal("stdin changed")
	}

	enc := json.NewEncoder(guest)
	for _, frame := range []proto.Frame{
		{Kind: "stderr", Data: []byte("oops")},
		{Kind: "stdout", Data: input},
		{Kind: "exit", Code: 42},
	} {
		if err := enc.Encode(frame); err != nil {
			t.Fatal(err)
		}
	}

	if err := <-done; err != nil || code != 42 || diag.String() != "oops" || !bytes.Equal(out.Bytes(), input) {
		t.Fatalf("Run: %d, %v, stderr %q, stdout length %d", code, err, diag.String(), out.Len())
	}
}

func TestTerminal(t *testing.T) {
	t.Parallel()

	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}

	defer master.Close()
	defer slave.Close()

	fd := int(slave.Fd())

	before, err := term.GetState(fd)
	if err != nil {
		t.Fatal(err)
	}

	if err := pty.Setsize(master, &pty.Winsize{Rows: 24, Cols: 80}); err != nil {
		t.Fatal(err)
	}

	client, guest := connect(t)
	done := make(chan error, 1)

	go func() {
		_, err := Run(t.Context(), client, nil, slave, slave, io.Discard)
		done <- err
	}()

	dec := json.NewDecoder(guest)
	read[proto.Request](t, dec)

	if mode := read[proto.Frame](t, dec); mode.Kind != "tty" || mode.Width != 80 || mode.Height != 24 {
		t.Fatalf("mode: %+v", mode)
	}

	if _, err := master.Write([]byte{3}); err != nil {
		t.Fatal(err)
	}

	if frame := read[proto.Frame](t, dec); frame.Kind != "stdin" || !bytes.Equal(frame.Data, []byte{3}) {
		t.Fatalf("raw input: %+v", frame)
	}

	if err := pty.Setsize(master, &pty.Winsize{Rows: 40, Cols: 100}); err != nil {
		t.Fatal(err)
	}

	if err := syscall.Kill(os.Getpid(), syscall.SIGWINCH); err != nil {
		t.Fatal(err)
	}

	if frame := read[proto.Frame](t, dec); frame.Kind != "resize" || frame.Width != 100 || frame.Height != 40 {
		t.Fatalf("resize: %+v", frame)
	}

	guest.Close()

	if err := <-done; err == nil {
		t.Fatal("expected disconnect error")
	}

	after, err := term.GetState(fd)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("terminal not restored: %v", err)
	}
}

func TestCancelWithOpenStdin(t *testing.T) {
	t.Parallel()

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}

	defer reader.Close()
	defer writer.Close()

	client, guest := connect(t)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)

	go func() {
		_, err := Run(ctx, client, nil, reader, io.Discard, io.Discard)
		done <- err
	}()

	dec := json.NewDecoder(guest)
	read[proto.Request](t, dec)
	read[proto.Frame](t, dec)
	cancel()

	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
}

func TestLinuxSignalNumbers(t *testing.T) {
	t.Parallel()

	client, guest := connect(t)
	defer client.Close()

	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)

	signals := make(chan os.Signal, 3)
	signals <- syscall.SIGINT

	signals <- syscall.SIGUSR1

	signals <- syscall.SIGUSR2

	go forwardSignals(ctx, cancel, json.NewEncoder(client), signals, -1, false)

	dec := json.NewDecoder(guest)
	for _, code := range []int{2, 10, 12} {
		if frame := read[proto.Frame](t, dec); frame.Kind != "signal" || frame.Code != code {
			t.Fatalf("want Linux signal %d, got %+v", code, frame)
		}
	}
}
