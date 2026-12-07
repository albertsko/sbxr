package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/vmstore"
)

func runTestDaemon(t *testing.T, store vmstore.Store) (context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())

	done := make(chan error, 1)
	go func() { done <- Run(ctx, store, testVersion, slog.New(slog.DiscardHandler)) }()

	t.Cleanup(cancel)

	client := Client{Run: store.Run}

	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()

	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case err := <-done:
			t.Fatalf("daemon exited before serving: %v", err)
		case <-deadline.C:
			t.Fatal("daemon did not bind")
		case <-ticker.C:
			if _, _, err := client.List(t.Context()); err == nil {
				return cancel, done
			}
		}
	}
}

func TestDaemonParallelStop(t *testing.T) {
	t.Parallel()
	store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortDirectory(t)}
	arrived := make(chan string, 2)

	release := make(chan struct{})
	defer close(release)

	for _, name := range []string{"alpha", "beta"} {
		serveUnix(
			t,
			filepath.Join(store.Run, "vms", name, "ctl.sock"),
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Sbxr-Version", testVersion)

				if r.URL.Path == "/v1/status" {
					fmt.Fprint(w, `{"state":"running"}`)
					return
				}

				arrived <- name

				select {
				case <-release:
				case <-r.Context().Done():
				}
			}),
		)
	}

	cancel, done := runTestDaemon(t, store)
	cancel()

	seen := map[string]bool{}

	for range 2 {
		select {
		case name := <-arrived:
			seen[name] = true
		case <-time.After(3 * time.Second):
			t.Fatal("both hosts must receive stop before either is released")
		}
	}

	if !seen["alpha"] || !seen["beta"] {
		t.Fatalf("stop destinations: %v", seen)
	}

	release <- struct{}{}

	release <- struct{}{}

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown did not finish")
	}
}

func TestDaemonDetachStopsNoHosts(t *testing.T) {
	t.Parallel()
	store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortDirectory(t)}
	stopped := make(chan struct{}, 1)

	serveUnix(
		t,
		filepath.Join(store.Run, "vms", "alpha", "ctl.sock"),
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Sbxr-Version", testVersion)

			if r.URL.Path == "/v1/stop" {
				stopped <- struct{}{}
			}

			fmt.Fprint(w, `{"state":"running"}`)
		}),
	)

	_, done := runTestDaemon(t, store)
	if err := (Client{Run: store.Run}).Detach(t.Context(), testVersion); err != nil {
		t.Fatalf("detach acknowledgment: %v", err)
	}

	select {
	case err := <-done:
		if !errors.Is(err, ErrDetached) {
			t.Fatalf("detach: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("detach did not finish")
	}

	select {
	case <-stopped:
		t.Fatal("detach stopped a host")
	default:
	}

	if _, err := os.Lstat(filepath.Join(store.Run, "daemon.sock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket remains: %v", err)
	}

	lock, err := lockDaemon(store.Run)
	if err != nil {
		t.Fatalf("lock retained: %v", err)
	}

	lock.Close()
}

func TestDaemonContenderPreservesSocket(t *testing.T) {
	t.Parallel()
	store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortDirectory(t)}
	cancel, done := runTestDaemon(t, store)

	err := Run(t.Context(), store, testVersion, slog.Default())
	if !errors.Is(err, vmstore.ErrBusy) {
		t.Fatalf("contender: %v", err)
	}

	if _, _, err := (Client{Run: store.Run}).List(t.Context()); err != nil {
		t.Fatalf("owner socket unusable: %v", err)
	}

	cancel()

	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestDaemonStartAdmission(t *testing.T) {
	t.Parallel()
	s := newServer(
		vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortDirectory(t)},
		testVersion,
		slog.Default(),
	)
	s.closeAdmission()

	_, err := s.start(t.Context(), "alpha", nil)
	if !errors.Is(err, errClosing) {
		t.Fatalf("start after shutdown: %v", err)
	}
}

func TestDaemonForcesAfterGrace(t *testing.T) {
	t.Parallel()

	for _, reject := range []bool{false, true} {
		t.Run(fmt.Sprintf("reject-%t", reject), func(t *testing.T) {
			t.Parallel()
			store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: shortDirectory(t)}
			graceful := make(chan struct{}, 1)
			forced := make(chan struct{}, 1)

			serveUnix(
				t,
				filepath.Join(store.Run, "vms", "alpha", "ctl.sock"),
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("X-Sbxr-Version", testVersion)

					if r.URL.Path == "/v1/status" {
						fmt.Fprint(w, `{"state":"running"}`)
						return
					}

					if r.URL.Query().Get("force") == "1" {
						forced <- struct{}{}
						return
					}

					graceful <- struct{}{}

					if reject {
						http.Error(w, "cannot stop workload", http.StatusBadGateway)
						return
					}

					<-r.Context().Done()
				}),
			)
			cancel, done := runTestDaemon(t, store)
			began := time.Now()

			cancel()

			select {
			case <-graceful:
			case <-time.After(time.Second):
				t.Fatal("graceful stop missing")
			}

			select {
			case <-forced:
			case <-time.After(28 * time.Second):
				t.Fatal("force stop missing")
			}

			if time.Since(began) < 24*time.Second {
				t.Fatal("force did not allow the 25-second grace")
			}

			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("shutdown exceeded budget")
			}
		})
	}
}
