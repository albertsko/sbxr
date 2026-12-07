package main

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/proto"
)

func TestRedirectedExecOutputDoesNotAllocateTTY(t *testing.T) {
	t.Parallel()

	if os.Getenv("SBXR_T8_TTY_TEST") == "1" {
		if !execTerminal(os.Stdin, os.Stdout) {
			t.Fatal("script did not provide terminals")
		}

		if execTerminal(os.Stdin, &bytes.Buffer{}) {
			t.Fatal("redirected stdout still allocated TTY")
		}

		return
	}

	if runtime.GOOS != "darwin" {
		t.Skip("macOS script terminal driver")
	}

	command := exec.CommandContext(
		t.Context(),
		"script",
		"-q",
		"/dev/null",
		os.Args[0],
		"-test.run=^TestRedirectedExecOutputDoesNotAllocateTTY$",
	)

	command.Env = append(os.Environ(), "SBXR_T8_TTY_TEST=1")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("terminal selection: %v\n%s", err, output)
	}
}

func TestExecPropagatesInputReadError(t *testing.T) {
	//nolint:usetesting // macOS Unix sockets require a short isolated HOME.
	root, err := os.MkdirTemp("/tmp", "sx-input-")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(root) })
	t.Setenv("HOME", root)
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(root, "run"))

	store, err := commandStore()
	if err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(store.Run, "vms", "test")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", filepath.Join(dir, "ctl.sock"))
	if err != nil {
		t.Fatal(err)
	}

	received := make(chan string, 1)
	disconnected := make(chan bool, 1)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)

		conn, buffer, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()

		_, _ = buffer.WriteString(
			"HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + proto.ExecUpgrade + "\r\n\r\n",
		)
		_ = buffer.Flush()

		var prefix bytes.Buffer

		for {
			frame, err := proto.ReadExecFrame(conn)
			if err != nil {
				received <- prefix.String()

				disconnected <- true

				return
			}

			if frame.Type == 1 {
				prefix.Write(frame.Data)
				continue
			}

			received <- prefix.String()

			disconnected <- false

			_ = proto.WriteExecFrame(conn, proto.ExecFrame{Type: 6, Data: []byte{0, 0, 0, 0}})

			return
		}
	})}

	t.Cleanup(func() { _ = server.Close() })

	go func() { _ = server.Serve(listener) }()

	inputErr := errors.New("input device failed")
	command := execCommand()
	command.SetContext(t.Context())
	command.SetIn(io.MultiReader(bytes.NewBufferString("prefix"), failingInput{inputErr}))
	command.SetOut(io.Discard)
	command.SetErr(io.Discard)

	err = runExec(command, []string{"test", "cat"})
	if !errors.Is(err, inputErr) {
		t.Errorf("exec error = %v, want input error", err)
	}

	if prefix := <-received; prefix != "prefix" {
		t.Errorf("received %q", prefix)
	}

	if !<-disconnected {
		t.Error("read failure sent successful EOF instead of cancelling stream")
	}
}

type failingInput struct{ err error }

func (r failingInput) Read([]byte) (int, error) { return 0, r.err }

func TestExecInputAllowsGuestToCloseStdin(t *testing.T) {
	t.Parallel()

	reader, writer := net.Pipe()

	_ = reader.Close()
	defer writer.Close()

	err := sendExecInput(bytes.NewBufferString("unused input"), func(frame proto.ExecFrame) error {
		return proto.WriteExecFrame(writer, frame)
	}, func(error) {})
	if err != nil {
		t.Fatalf("closed guest stdin overrode command result: %v", err)
	}
}

func TestExecReadErrorPrecedesBlockedInputWrite(t *testing.T) {
	t.Parallel()

	conn, guest := net.Pipe()
	defer conn.Close()
	defer guest.Close()

	inputErr := errors.New("partial read failed")
	writing := make(chan struct{})
	release := make(chan struct{})
	sent := make(chan struct{})

	t.Cleanup(func() {
		close(release)

		select {
		case <-sent:
		case <-time.After(2 * time.Second):
			t.Error("input sender did not finish")
		}
	})

	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}

	go func() {
		select {
		case <-writing:
		case <-time.After(2 * time.Second):
			return
		}

		_ = proto.WriteExecFrame(guest, proto.ExecFrame{Type: 6, Data: []byte{0, 0, 0, 0}})
	}()

	err := execStream(conn, partialInput{inputErr}, io.Discard, io.Discard, func(frame proto.ExecFrame) error {
		defer close(sent)

		if frame.Type != 1 || string(frame.Data) != "prefix" {
			t.Errorf("input frame = %+v", frame)
		}

		close(writing)
		<-release

		return nil
	})
	if !errors.Is(err, inputErr) {
		t.Fatalf("guest success lost an observed read error: %v", err)
	}
}

type partialInput struct{ err error }

func (r partialInput) Read(data []byte) (int, error) { return copy(data, "prefix"), r.err }

func TestExecSuccessDoesNotWaitForIdleInput(t *testing.T) {
	t.Parallel()

	conn, guest := net.Pipe()
	defer conn.Close()
	defer guest.Close()

	input, writer := io.Pipe()
	defer input.Close()
	defer writer.Close()

	go func() { _ = proto.WriteExecFrame(guest, proto.ExecFrame{Type: 6, Data: []byte{0, 0, 0, 0}}) }()

	result := make(chan error, 1)
	go func() {
		result <- execStream(conn, input, io.Discard, io.Discard, func(frame proto.ExecFrame) error {
			return proto.WriteExecFrame(conn, frame)
		})
	}()

	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("clean guest exit: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("guest exit waited for idle stdin")
	}
}
