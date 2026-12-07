package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/vmstore"
)

func TestUpgradeVersionOrder(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		running, current string
		want             bool
	}{
		{testVersion, "v0.2.1", true},
		{"v0.2.0", testUpgradeVersion, true},
		{testUpgradeVersion, testVersion, false},
		{testVersion, testVersion, false},
		{"0.2.1-rc.1", testUpgradeVersion, true},
		{testUpgradeVersion, "0.2.1-rc.1", false},
		{"0.2.1-rc.2", "0.2.1-rc.10", true},
		{"0.2.0+one", "v0.2.0+two", false},
		{"0.2.0+one", "0.2.1+two", true},
		{testDevVersion, testDevVersion, false},
		{"", testUpgradeVersion, false},
		{testVersion, "", false},
		{"bad", testUpgradeVersion, false},
		{testVersion, testDevVersion, false},
		{"01.2.0", testUpgradeVersion, false},
		{"0.2", testUpgradeVersion, false},
		{"0", testUpgradeVersion, false},
		{"v0.1", testUpgradeVersion, false},
		{testVersion, "0.3", false},
		{testVersion, "1", false},
		{"0.1-rc.1", testUpgradeVersion, false},
	} {
		t.Run(test.running+"/"+test.current, func(t *testing.T) {
			t.Parallel()

			if got := OlderVersion(test.running, test.current); got != test.want {
				t.Fatalf("OlderVersion(%q, %q) = %t, want %t", test.running, test.current, got, test.want)
			}
		})
	}
}

func TestConcurrentDetach(t *testing.T) {
	t.Parallel()

	s := newServer(vmstore.Store{}, testUpgradeVersion, slog.New(slog.DiscardHandler))
	defer s.closeAdmission()

	for _, match := range []string{"", `"0.2.0"`, testUpgradeVersion, "*"} {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/detach", nil)
		request.Header.Set("If-Match", match)

		response := httptest.NewRecorder()
		s.ServeHTTP(response, request)

		if response.Code != http.StatusPreconditionFailed ||
			response.Header().Get("X-Sbxr-Version") != testUpgradeVersion {
			t.Fatalf("stale/missing conditional detach %q: %d %v", match, response.Code, response.Header())
		}

		select {
		case <-s.detach:
			t.Fatal("stale request detached newer daemon")
		default:
		}
	}

	var (
		accepted atomic.Int32
		workers  sync.WaitGroup
	)
	for range 8 {
		workers.Go(func() {
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/detach", nil)
			request.Header.Set("If-Match", `"0.2.1"`)

			response := httptest.NewRecorder()
			s.ServeHTTP(response, request)

			if response.Code == http.StatusAccepted {
				accepted.Add(1)
			} else if response.Code != http.StatusPreconditionFailed {
				t.Errorf("concurrent detach: %d", response.Code)
			}
		})
	}

	workers.Wait()

	if accepted.Load() != 1 {
		t.Fatalf("accepted detach count = %d, want 1", accepted.Load())
	}
}

func TestUpgradeWait(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{
		"accepted", "precondition", "eof", "newer", testOldRespawn, testInvalidRespawn, testShorthandRespawn,
		testTimeout, testRejected,
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			run := shortDirectory(t)

			var detaches, probes atomic.Int32

			serveUnix(
				t,
				filepath.Join(run, "daemon.sock"),
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("X-Sbxr-Version", testVersion)

					if r.URL.Path == "/v1/detach" {
						detaches.Add(1)

						if r.Header.Get("If-Match") != `"0.2.0"` {
							t.Errorf("If-Match = %q", r.Header.Get("If-Match"))
						}

						switch mode {
						case "precondition":
							w.WriteHeader(http.StatusPreconditionFailed)
						case "eof":
							panic(http.ErrAbortHandler)
						case testTimeout:
							<-r.Context().Done()
						case testRejected:
							http.Error(w, "detach rejected", http.StatusInternalServerError)
						default:
							w.WriteHeader(http.StatusAccepted)
						}

						return
					}

					probes.Add(1)

					if detaches.Load() != 0 && mode != testOldRespawn {
						w.Header().Set("X-Sbxr-Version", "v0.2.1")

						if mode == "newer" {
							w.Header().Set("X-Sbxr-Version", "0.3.0")
						}

						if mode == testInvalidRespawn {
							w.Header().Set("X-Sbxr-Version", testDevVersion)
						}

						if mode == testShorthandRespawn {
							w.Header().Set("X-Sbxr-Version", "1")
						}
					}

					fmt.Fprint(w, "[]")
				}),
			)

			ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
			defer cancel()

			err := Upgrade(ctx, Client{Run: run}, testUpgradeVersion)

			switch mode {
			case testOldRespawn, testInvalidRespawn, testShorthandRespawn, testTimeout:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("upgrade must time out: %v", err)
				}
			case testRejected:
				if err == nil {
					t.Fatal("rejected detach succeeded")
				}
			default:
				if err != nil {
					t.Fatal(err)
				}

				if probes.Load() < 2 {
					t.Fatal("upgrade did not wait for replacement")
				}
			}

			if detaches.Load() != 1 {
				t.Fatalf("detach requests = %d, want 1", detaches.Load())
			}
		})
	}
}

func TestUpgradeUnorderedOrAbsent(t *testing.T) {
	t.Parallel()

	for _, running := range []string{testUpgradeVersion, "0.3.0", testDevVersion, "", "0.2.1+build", "0.2", "0"} {
		t.Run(running, func(t *testing.T) {
			t.Parallel()
			run := shortDirectory(t)

			var detaches atomic.Int32

			serveUnix(
				t,
				filepath.Join(run, "daemon.sock"),
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if running != "" {
						w.Header().Set("X-Sbxr-Version", running)
					}

					if r.Method == http.MethodPost {
						detaches.Add(1)
					}

					fmt.Fprint(w, "[]")
				}),
			)

			err := Upgrade(t.Context(), Client{Run: run}, testUpgradeVersion)
			if (err != nil) != (running == "") || detaches.Load() != 0 {
				t.Fatalf("unordered/missing version: %v, detach requests=%d", err, detaches.Load())
			}
		})
	}

	if err := Upgrade(t.Context(), Client{Run: shortDirectory(t)}, testUpgradeVersion); err != nil {
		t.Fatalf("absent daemon: %v", err)
	}
}

func TestUpgradeProbeTimeout(t *testing.T) {
	t.Parallel()
	run := shortDirectory(t)
	serveUnix(t, filepath.Join(run, "daemon.sock"), http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()

	if err := Upgrade(ctx, Client{Run: run}, testUpgradeVersion); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unbounded initial probe: %v", err)
	}
}

const (
	testUpgradeVersion   = "0.2.1"
	testDevVersion       = "dev"
	testOldRespawn       = "old-respawn"
	testInvalidRespawn   = "invalid-respawn"
	testShorthandRespawn = "shorthand-respawn"
	testRejected         = "rejected"
)

func TestUpgradeStaleSocket(t *testing.T) {
	t.Parallel()
	run := shortDirectory(t)

	socket, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(run, "daemon.sock"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}

	socket.SetUnlinkOnClose(false)
	socket.Close()

	if err := Upgrade(t.Context(), Client{Run: run}, testUpgradeVersion); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeUnorderedCLIDoesNotProbe(t *testing.T) {
	t.Parallel()
	run := shortDirectory(t)

	var requests atomic.Int32

	serveUnix(t, filepath.Join(run, "daemon.sock"), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "unrelated protocol", http.StatusInternalServerError)
	}))

	for _, current := range []string{testDevVersion, "", "bad-version", "0.3", "1"} {
		if err := Upgrade(t.Context(), Client{Run: run}, current); err != nil {
			t.Errorf("unorderable CLI: %v", err)
		}
	}

	if requests.Load() != 0 {
		t.Fatalf("unorderable CLI made %d probes", requests.Load())
	}
}

func TestUpgradeOlderDaemonWithoutStatus(t *testing.T) {
	t.Parallel()
	run := shortDirectory(t)

	var detached atomic.Bool

	serveUnix(t, filepath.Join(run, "daemon.sock"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if detached.Load() {
			w.Header().Set("X-Sbxr-Version", testUpgradeVersion)
			fmt.Fprint(w, "{}")

			return
		}

		w.Header().Set("X-Sbxr-Version", testVersion)

		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}

		detached.Store(true)
		w.WriteHeader(http.StatusAccepted)
	}))

	if err := Upgrade(t.Context(), Client{Run: run}, testUpgradeVersion); err != nil || !detached.Load() {
		t.Fatalf("older daemon without status route: detached=%t error=%v", detached.Load(), err)
	}
}

func TestUpgradeInterruptedProbe(t *testing.T) {
	t.Parallel()
	run := shortDirectory(t)
	socket := filepath.Join(run, "daemon.sock")

	var (
		dropped     atomic.Bool
		replacement atomic.Int32
		replaced    = make(chan struct{})
	)

	serveUnix(t, socket, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || dropped.Swap(true) {
			t.Errorf("old daemon request after detach: %s %s", r.Method, r.URL.Path)
			return
		}

		if err := os.Remove(socket); err != nil {
			t.Error(err)
		}

		go func() {
			defer close(replaced)

			time.Sleep(100 * time.Millisecond) // The CLI must keep waiting through the missing socket.
			serveReplacement(t, socket, &replacement)
		}()

		panic(http.ErrAbortHandler)
	}))

	defer func() { <-replaced }()

	if err := Upgrade(t.Context(), Client{Run: run}, testUpgradeVersion); err != nil {
		t.Fatalf("interrupted initial probe: %v", err)
	}

	if replacement.Load() == 0 {
		t.Fatal("upgrade returned before the replacement answered")
	}
}

func TestUpgradeObservedDaemonDisappears(t *testing.T) {
	t.Parallel()
	run := shortDirectory(t)
	socket := filepath.Join(run, "daemon.sock")

	var replacement atomic.Int32

	replaced := make(chan struct{})

	go func() {
		defer close(replaced)

		time.Sleep(100 * time.Millisecond) // The CLI must wait for the replacement of the observed daemon.
		serveReplacement(t, socket, &replacement)
	}()

	defer func() { <-replaced }()

	if err := UpgradeObserved(t.Context(), Client{Run: run}, testVersion, testUpgradeVersion); err != nil {
		t.Fatalf("observed daemon disappeared: %v", err)
	}

	if replacement.Load() == 0 {
		t.Fatal("upgrade returned before the replacement answered")
	}
}

func TestUpgradeInterruptionErrors(t *testing.T) {
	t.Parallel()

	for _, err := range []error{io.EOF, io.ErrUnexpectedEOF, syscall.ECONNRESET, syscall.EPIPE} {
		if !interrupted(fmt.Errorf("daemon request: %w", err)) {
			t.Errorf("%v is not a detach interruption", err)
		}
	}

	if interrupted(syscall.EACCES) {
		t.Error("permission failure treated as a detach interruption")
	}
}

// serveReplacement serves a newer daemon at socket until the test ends and counts its requests.
func serveReplacement(t *testing.T, socket string, requests *atomic.Int32) {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Error(err)
		return
	}

	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("X-Sbxr-Version", testUpgradeVersion)
		fmt.Fprint(w, "{}")
	})
	server := &http.Server{Handler: handler, ReadHeaderTimeout: time.Second}

	t.Cleanup(func() { _ = server.Close() })

	go func() { _ = server.Serve(listener) }()
}
