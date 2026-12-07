package workload_test

import (
	"testing"

	"github.com/albertsko/sbxr/internal/guest/workload"
	"github.com/albertsko/sbxr/internal/vm"
)

func TestEmptyWorkloadStaysAvailable(t *testing.T) {
	t.Parallel()
	supervisor := workload.New(t.TempDir(), nil)

	got := supervisor.Start(t.Context(), "demo", vm.ImageConfig{})
	if got.State != "running" || got.Workload != "none" {
		t.Fatalf("status = %#v", got)
	}

	again := supervisor.Start(t.Context(), "demo", vm.ImageConfig{Entrypoint: []string{"/missing"}})
	if again.Workload != "none" {
		t.Fatalf("retried initialized workload: %#v", again)
	}
}

func TestInvalidWorkloadStaysAvailable(t *testing.T) {
	t.Parallel()
	supervisor := workload.New(t.TempDir(), nil)

	got := supervisor.Start(t.Context(), "demo", vm.ImageConfig{Entrypoint: []string{probeCommand}, User: "missing"})
	if got.State != "running" || got.Workload != "failed" || got.Reason == "" || got.ExitCode != nil {
		t.Fatalf("status = %#v", got)
	}
}
