package workload_test

import (
	"os"
	"testing"

	"github.com/albertsko/sbxr/internal/guest/workload"
	"github.com/albertsko/sbxr/internal/vm"
)

func TestEmptyWorkloadStaysAvailable(t *testing.T) {
	t.Parallel()
	supervisor := workload.New(t.TempDir(), nil)

	got, err := supervisor.Start(t.Context(), "demo", vm.ImageConfig{}, nil)
	if err != nil {
		t.Fatal(err)
	}

	if got.State != "running" || got.Workload != "none" {
		t.Fatalf("status = %#v", got)
	}

	again, err := supervisor.Start(t.Context(), "demo", vm.ImageConfig{Entrypoint: []string{"/missing"}}, nil)
	if err != nil {
		t.Fatal(err)
	}

	if again.Workload != "none" {
		t.Fatalf("retried initialized workload: %#v", again)
	}
}

func TestInvalidWorkloadStaysAvailable(t *testing.T) {
	t.Parallel()
	supervisor := workload.New(t.TempDir(), nil)

	got, err := supervisor.Start(
		t.Context(),
		"demo",
		vm.ImageConfig{Entrypoint: []string{probeCommand}, User: "missing"},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	if got.State != "running" || got.Workload != "failed" || got.Reason == "" || got.ExitCode != nil {
		t.Fatalf("status = %#v", got)
	}
}

func TestStopBeforeInitializeIsTerminal(t *testing.T) {
	t.Parallel()
	root := t.TempDir()

	supervisor := workload.New(root, nil)
	if err := supervisor.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}

	got, err := supervisor.Start(t.Context(), "demo", vm.ImageConfig{}, nil)
	if err != nil {
		t.Fatal(err)
	}

	if got.State != "stopping" {
		t.Fatalf("initialization reversed stop: %#v", got)
	}

	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("initialization touched stopped root: %v, %v", entries, err)
	}
}
