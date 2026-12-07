package daemon

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/vmrun"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

//nolint:forbidigo // Guard child roles before the Go test runner can recurse.
func TestMain(m *testing.M) {
	for _, arg := range os.Args[1:] {
		if arg == "__vm-host" || arg == "__vm" {
			if len(os.Args) > 2 && os.Args[1] == "__vm-host" && os.Getenv("SBXR_TEST_DAEMON_HOST") == "1" {
				if os.Getenv("SBXR_TEST_REAL_HOST") == "1" && os.Args[2] != testFailedWorkload {
					store := vmstore.Store{
						State: os.Getenv("SBXR_PRIVATE_STATE"),
						Run:   os.Getenv("SBXR_PRIVATE_RUN"),
						Cache: os.Getenv("SBXR_PRIVATE_CACHE"),
					}
					if err := vmrun.Host(context.Background(), store, os.Args[2], nil); err != nil {
						os.Exit(3)
					}

					os.Exit(0)
				}

				if err := daemonTestHost(os.Args[2]); err != nil {
					fmt.Fprintln(os.Stderr, err)
					os.Exit(3)
				}

				os.Exit(0)
			}

			os.Exit(2)
		}
	}

	os.Exit(m.Run())
}

//nolint:wrapcheck // This subprocess helper reports the original failure to its parent.
func daemonTestHost(name string) error {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer cancel()

	store := vmstore.Store{
		State: os.Getenv("SBXR_PRIVATE_STATE"),
		Run:   os.Getenv("SBXR_PRIVATE_RUN"),
		Cache: os.Getenv("SBXR_PRIVATE_CACHE"),
	}
	lock, err := store.Lock(name)
	if err != nil {
		return err
	}
	defer lock.Close()

	ready := os.NewFile(3, "startup")
	defer ready.Close()

	if err := os.WriteFile(
		filepath.Join(store.Cache, name+".launched"),
		[]byte(strings.Join(os.Args[1:], " ")),
		0o600,
	); err != nil {
		return err
	}

	if name == "unready" {
		<-ctx.Done()
		return fmt.Errorf("unready host canceled: %w", ctx.Err())
	}

	if err := waitHostGate(ctx, store.Cache, name+".bind"); err != nil {
		return err
	}

	socket := filepath.Join(store.Run, "vms", name, "ctl.sock")
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		return err
	}

	listener, err := (&net.ListenConfig{}).Listen(ctx, "unix", socket)
	if err != nil {
		return err
	}
	defer listener.Close()

	stop := make(chan struct{})
	done := make(chan struct{})

	var once sync.Once

	server := &http.Server{
		ReadHeaderTimeout: time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Sbxr-Version", testVersion)

			if r.URL.Path == "/v1/stop" {
				if name == "force-pending" {
					if r.URL.Query().Get("force") != "1" {
						http.Error(w, "grace rejected", http.StatusBadGateway)
						return
					}

					if err := os.WriteFile(filepath.Join(store.Cache, name+".forced"), nil, 0o600); err != nil {
						http.Error(w, err.Error(), http.StatusInternalServerError)
						return
					}
				}

				once.Do(func() { close(stop) })
				<-done

				return
			}

			fmt.Fprint(w, `{"state":"running","workload":"none"}`)
		}),
	}

	defer server.Close()
	go func() { _ = server.Serve(listener) }()

	if name == "force-pending" {
		<-stop
	} else {
		if err := waitHostGate(ctx, store.Cache, name+".ready"); err != nil {
			return err
		}

		status := proto.Status{State: testRunning, Workload: "none"}
		if name == testFailedWorkload {
			status.Workload, status.Reason = testWorkloadFailed, "missing executable"
		}

		if err := guestapi.WriteFrame(ready, struct {
			Status proto.Status `json:"status"`
		}{Status: status}); err != nil {
			return err
		}

		ready.Close()

		select {
		case <-stop:
		case <-ctx.Done():
		}
	}

	ready.Close()

	listener.Close()
	lock.Close()
	close(done)

	shutdown, cancelShutdown := context.WithTimeout(context.Background(), time.Second)
	defer cancelShutdown()

	return server.Shutdown(shutdown)
}

func waitHostGate(ctx context.Context, root, name string) error {
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()

	timeout := time.NewTimer(10 * time.Second)
	defer timeout.Stop()

	for {
		if _, err := os.Stat(filepath.Join(root, name)); err == nil {
			return nil
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for host gate: %w", ctx.Err())
		case <-timeout.C:
			return fmt.Errorf("host gate timed out: %s", name)
		case <-ticker.C:
		}
	}
}

func hostGate(t *testing.T, store vmstore.Store, name string) {
	t.Helper()

	if err := os.WriteFile(filepath.Join(store.Cache, name), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}
