package main

import (
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/vm"
)

const (
	envCommandName       = "env"
	logsCommandName      = "logs"
	autostartCommandName = "autostart"
	autostartOff         = "off"
)

// createTestVM publishes daemonTestVM without installing a guest.
func createTestVM(t *testing.T, store vmstore.Store) {
	t.Helper()

	config := vm.DefaultConfig(
		vm.Image{Ref: "cli-fixture", Digest: "sha256:" + strings.Repeat("a", 64)},
		runtime.GOARCH,
	)

	config.DiskGiB = 1
	if err := store.Create(daemonTestVM, config, func(string, *os.File) error { return nil }); err != nil {
		t.Fatal(err)
	}
}
