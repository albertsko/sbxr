package vmrun

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestControlResponseVersions(t *testing.T) {
	t.Parallel()
	t.Run("status-metadata", func(t *testing.T) {
		t.Parallel()

		for _, version := range []string{"0.2.0", ""} {
			t.Run("version="+version, func(t *testing.T) {
				t.Parallel()
				store := vmstore.Store{Run: shortRunDir(t)}
				listener := versionListener(t, controlPath(store, "alpha"))

				server := &http.Server{
					ReadHeaderTimeout: time.Second,
					Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("X-Sbxr-Version", version)
						_, _ = fmt.Fprint(w, `{"state":"running","workload":"none"}`)
					}),
				}
				serving := make(chan struct{})

				go func() { _ = server.Serve(listener); close(serving) }()

				t.Cleanup(func() { _ = server.Close(); <-serving })

				status, got, err := StatusVersion(t.Context(), store, "alpha")
				if version == "" {
					if err == nil || !strings.Contains(err.Error(), "version") {
						t.Fatalf("missing version = %+v %q %v", status, got, err)
					}
				} else if err != nil || got != version || status.State != vmRunning {
					t.Fatalf("status metadata = %+v %q %v", status, got, err)
				}
			})
		}
	})
	t.Run("http-errors", func(t *testing.T) {
		t.Parallel()

		for _, test := range []struct {
			path, method string
			state        string
			code         int
		}{
			{versionStatusEndpoint, http.MethodGet, vmStarting, 200},
			{"/missing", http.MethodGet, vmStarting, 404},
			{"/v1/exec", http.MethodPost, vmStarting, 400},
			{versionStatusEndpoint, http.MethodGet, vmRunning, 503},
		} {
			control := &hostControl{
				status: proto.Status{State: test.state},
				guest:  guestclient.New(filepath.Join(shortRunDir(t), "missing")),
			}
			reply := httptest.NewRecorder()
			control.ServeHTTP(reply, httptest.NewRequestWithContext(t.Context(), test.method, test.path, nil))

			if reply.Code != test.code || reply.Header().Get("X-Sbxr-Version") != Version {
				t.Fatalf("%s: %d %v", test.path, reply.Code, reply.Header())
			}
		}
	})
	t.Run("upgrade", func(t *testing.T) {
		t.Parallel()
		run := shortRunDir(t)
		guestPath := filepath.Join(run, "guest.sock")
		guest := versionListener(t, guestPath)
		done := make(chan error, 1)

		go func() {
			conn, err := guest.Accept()
			if err != nil {
				done <- err
				return
			}
			defer conn.Close()

			var (
				hello guestapi.Hello
				setup proto.ExecSetup
			)

			if err := guestapi.ReadFrame(conn, &hello); err != nil {
				done <- err
				return
			}

			if err := guestapi.ReadFrame(conn, &setup); err != nil {
				done <- err
				return
			}

			if err := guestapi.WriteFrame(conn, guestapi.ShellResizeResult{}); err != nil {
				done <- err
				return
			}

			done <- proto.WriteExecFrame(conn, proto.ExecFrame{Type: 6, Data: []byte{0, 0, 0, 42}})
		}()

		control := versionListener(t, filepath.Join(run, "ctl.sock"))

		server := &http.Server{Handler: &hostControl{guest: guestclient.New(guestPath)}, ReadHeaderTimeout: time.Second}
		serving := make(chan struct{})

		go func() { _ = server.Serve(control); close(serving) }()

		t.Cleanup(func() { _ = server.Close(); <-serving })

		conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", control.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()

		if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}

		request := httptest.NewRequestWithContext(
			t.Context(),
			http.MethodPost,
			"http://vm/v1/exec",
			strings.NewReader(`{"argv":["/command"]}`),
		)
		request.Header.Set("Connection", "Upgrade")
		request.Header.Set("Upgrade", proto.ExecUpgrade)

		if err := request.Write(conn); err != nil {
			t.Fatal(err)
		}

		reader := bufio.NewReader(conn)

		reply, err := http.ReadResponse(reader, request)
		if err != nil {
			t.Fatal(err)
		}
		defer reply.Body.Close()

		if reply.StatusCode != http.StatusSwitchingProtocols || reply.Header.Get("X-Sbxr-Version") != Version {
			t.Fatalf("upgrade: %d %v", reply.StatusCode, reply.Header)
		}

		frame, err := proto.ReadExecFrame(reader)
		if err != nil || frame.Type != 6 || len(frame.Data) != 4 || frame.Data[3] != 42 {
			t.Fatalf("exit frame: %+v %v", frame, err)
		}

		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func versionListener(t *testing.T, path string) net.Listener {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = listener.Close() })

	return listener
}

const versionStatusEndpoint = "/v1/status"
