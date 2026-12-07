package vmrun

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/proto"
)

func TestExecUpgradePreservesBufferedFrames(t *testing.T) {
	t.Parallel()

	for _, upgrade := range []bool{false, true} {
		t.Run(map[bool]string{false: "rejected", true: "buffered"}[upgrade], func(t *testing.T) {
			t.Parallel()
			//nolint:usetesting // Keep the Unix socket below the macOS sockaddr_un limit.
			root, err := os.MkdirTemp("/tmp", "sx-exec-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(root)

			store := vmstore.Store{State: "", Cache: "", Run: root}

			socket := controlPath(store, "test")
			if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
				t.Fatal(err)
			}

			listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()

			done := make(chan error, 1)

			go func() {
				conn, err := listener.Accept()
				if err != nil {
					done <- err
					return
				}
				defer conn.Close()

				request, err := http.ReadRequest(bufio.NewReader(conn))
				if err != nil {
					done <- err
					return
				}

				_, _ = io.Copy(io.Discard, request.Body)
				_ = request.Body.Close()

				response := []byte("HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
				if upgrade {
					response = append(
						[]byte(
							"HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: sbxr-exec-v1\r\n\r\n",
						),
						6,
						0,
						0,
						0,
						4,
						0,
						0,
						0,
						42,
					)
				}

				_, err = conn.Write(response)
				done <- err
			}()

			conn, err := Exec(
				t.Context(),
				store,
				"test",
				proto.ExecRequest{Argv: []string{"/command"}, TTY: false, Rows: 0, Cols: 0, Shell: false},
			)
			if !upgrade {
				if err == nil {
					conn.Close()
					t.Fatal("accepted failed upgrade")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}

				defer conn.Close()

				frame, err := proto.ReadExecFrame(conn)
				if err != nil || frame.Type != 6 || len(frame.Data) != 4 || frame.Data[3] != 42 {
					t.Fatalf("buffered exit: %+v %v", frame, err)
				}
			}

			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestControlHangupWithBufferedInput(t *testing.T) {
	t.Parallel()

	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}

	connections := make([]net.Conn, 0, 2)

	for _, fd := range pair {
		file := os.NewFile(uintptr(fd), "control")
		conn, err := net.FileConn(file)
		_ = file.Close()

		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { _ = conn.Close() })

		connections = append(connections, conn)
	}

	guest, peer := net.Pipe()
	defer guest.Close()
	defer peer.Close()

	cancelled := make(chan struct{})

	failure := errors.New("cancel delivery failed")

	stop := watchControlDisconnect(
		t.Context(),
		connections[0],
		guest,
		func() error { close(cancelled); return failure },
	)
	defer stop()

	if _, err := connections[1].Write([]byte("unread input")); err != nil {
		t.Fatal(err)
	}

	_ = connections[1].Close()

	if err := peer.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}

	var data [1]byte
	if _, err := peer.Read(data[:]); !errors.Is(err, io.EOF) {
		t.Fatalf("guest connection retained after client hangup: %v", err)
	}

	select {
	case <-cancelled:
		if err := stop(); !errors.Is(err, failure) {
			t.Fatalf("cancel error lost: %v", err)
		}
	default:
		t.Fatal("guest exec cancellation was not requested")
	}
}
