package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/vmrun"
)

//nolint:paralleltest // The real host subprocess inherits a test-scoped environment.
func TestDetachDuringStart(t *testing.T) {
	store := daemonHostStore(t, "alpha")
	_, oldDone := runTestDaemon(t, store)
	client := Client{Run: store.Run}
	started := make(chan error, 1)

	go func() { _, err := client.Start(t.Context(), "alpha", nil); started <- err }()

	if err := waitHostGate(t.Context(), store.Cache, "alpha.launched"); err != nil {
		t.Fatal(err)
	}

	upgraded := make(chan error, 2)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	for range 2 {
		go func() { upgraded <- Upgrade(ctx, client, testUpgradeVersion) }()
	}
	// Detach closes the listener while keeping the admitted start and daemon lock alive.
	for {
		_, _, err := client.List(ctx)
		if err != nil {
			break
		}

		select {
		case <-ctx.Done():
			t.Fatal("upgrade did not detach")
		case <-time.After(5 * time.Millisecond):
		}
	}

	select {
	case err := <-oldDone:
		t.Fatalf("pending host abandoned: %v", err)
	default:
	}

	hostGate(t, store, "alpha.bind")
	hostGate(t, store, "alpha.ready")

	if err := <-started; err != nil {
		t.Fatalf("accepted start: %v", err)
	}

	if err := <-oldDone; !errors.Is(err, ErrDetached) {
		t.Fatalf("old daemon exit: %v", err)
	}

	before, err := os.Stat(filepath.Join(store.Run, "vms", "alpha", "ctl.sock"))
	if err != nil {
		t.Fatal(err)
	}

	config, err := store.Read("alpha")
	if err != nil {
		t.Fatal(err)
	}

	config.Autostart = true
	if err := store.SavePorts("alpha", config); err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(filepath.Join(store.Cache, "alpha.launched")); err != nil {
		t.Fatal(err)
	}

	replacementCtx, stop := context.WithCancel(t.Context())
	defer stop()

	replacementDone := make(chan error, 1)
	go func() {
		replacementDone <- Run(replacementCtx, store, testUpgradeVersion, slog.New(slog.DiscardHandler))
	}()

	for range 2 {
		if err := <-upgraded; err != nil {
			t.Fatalf("concurrent upgrade: %v", err)
		}
	}

	entries, version, err := client.List(t.Context())
	if err != nil || version != testUpgradeVersion || len(entries) != 1 || entries[0].State != "running" ||
		entries[0].Version != testVersion {
		t.Fatalf("rediscovered host: %+v daemon=%q err=%v", entries, version, err)
	}

	after, err := os.Stat(filepath.Join(store.Run, "vms", "alpha", "ctl.sock"))
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("host control socket replaced: %v", err)
	}

	lock, err := store.Lock("alpha")
	if lock != nil {
		lock.Close()
		t.Fatal("upgrade released active disk lock")
	}

	if err == nil {
		t.Fatal("host lost disk lock")
	}

	if err := client.Detach(t.Context(), testUpgradeVersion); err != nil {
		t.Fatal(err)
	}

	if err := <-replacementDone; !errors.Is(err, ErrDetached) {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(store.Cache, "alpha.launched")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("replacement autostart relaunched running host: %v", err)
	}

	status, err := vmrun.Status(t.Context(), store, "alpha")
	if err != nil || status.State != "running" {
		t.Fatalf("host after replacement detach: %+v %v", status, err)
	}
}

//nolint:paralleltest // The host subprocess inherits a test-scoped environment.
func TestStartResponseBeforeDetach(t *testing.T) {
	store := daemonHostStore(t, "alpha")
	hostGate(t, store, "alpha.bind")
	hostGate(t, store, "alpha.ready")

	s := newServer(store, testVersion, slog.New(slog.DiscardHandler))
	defer s.closeAdmission()

	handled := make(chan struct{})

	release := make(chan struct{})
	defer close(release)

	serveUnix(
		t,
		filepath.Join(store.Run, "daemon.sock"),
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.ServeHTTP(w, r)
			close(handled)
			// Hold net/http's handler completion after the daemon considers its response drained.
			<-release
		}),
	)

	result := make(chan error, 1)

	go func() { _, err := (Client{Run: store.Run}).Start(t.Context(), "alpha", nil); result <- err }()

	select {
	case <-handled:
	case <-time.After(3 * time.Second):
		t.Fatal("start handler did not finish")
	}

	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("start response: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("drained start still requires net/http response finalization")
	}
}
