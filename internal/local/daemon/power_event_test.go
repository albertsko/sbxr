package daemon

import (
	"testing"

	"github.com/albertsko/sbxr/internal/local/idle"
	"github.com/albertsko/sbxr/internal/proto/api"
)

func TestHostSuspendPausesAdmissionsWithoutWaking(t *testing.T) {
	t.Parallel()

	var actor host

	actor.ctx = t.Context()
	applyPowerEvent(t.Context(), &actor, idle.ContinuityResume)

	if actor.power.blocked || actor.vm.DesiredRunning {
		t.Fatal("resume changed an off host")
	}

	actor.lifecycle = api.HostStateRunning
	actor.vm.DesiredRunning = true
	actor.vm.Generation = 1
	tracker := actor.admission.tracker()
	applyPowerEvent(t.Context(), &actor, idle.ContinuitySuspend)

	if actor.admission.acquireDemand("docker_connections") != nil ||
		actor.admission.acquireRuntime(tracker, "dns_queries") != nil {
		t.Fatal("suspended host admitted new activity")
	}

	applyPowerEvent(t.Context(), &actor, idle.ContinuityResume)

	if !actor.power.blocked {
		t.Fatal("resume without verified guest clock reopened admission")
	}
}
