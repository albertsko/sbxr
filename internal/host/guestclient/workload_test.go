package guestclient_test

import (
	"testing"

	"github.com/albertsko/sbxr/internal/guest/agent"
	"github.com/albertsko/sbxr/internal/guest/workload"
)

func TestWorkloadStopAcknowledgement(t *testing.T) {
	t.Parallel()

	config := agent.DefaultConfig()
	config.Workload = workload.New(t.TempDir(), nil)

	client := startAgent(t, config)
	if err := client.StopWorkload(t.Context()); err != nil {
		t.Fatalf("valid stop acknowledgement rejected: %v", err)
	}
}

func TestWorkloadStopFailure(t *testing.T) {
	t.Parallel()

	client := startAgent(t, agent.DefaultConfig())
	if err := client.StopWorkload(t.Context()); err == nil {
		t.Fatal("unsupported stop succeeded")
	}
}
