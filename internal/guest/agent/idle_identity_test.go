package agent

import (
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestDrainingGateCannotBeAbortedOrCommitTwice(t *testing.T) {
	t.Parallel()

	id := guestapi.IdleIdentity{Version: guestapi.ActivityVersion, BootID: "boot", ObserverEpoch: 4, Sequence: 22}
	p := guestapi.IdleStopRequest{IdleIdentity: id, Fence: strings.Repeat("a", 64)}
	s := new(Server)
	s.idleGate.fence = guestapi.IdleStopResponse{IdleIdentity: id, Fence: p.Fence}
	s.idleGate.draining = true

	for _, confirmed := range []bool{false, true} {
		s.idleGate.confirmed = confirmed

		req := guestapi.Request{ID: 1, Method: guestapi.MethodAbortIdleStop}
		if resp := s.transitionIdle(t.Context(), req, p); resp.Error == nil || !s.idleGate.draining {
			t.Fatal("abort reopened a draining generation")
		}

		req.Method = guestapi.MethodCommitIdleStop
		if resp := s.transitionIdle(t.Context(), req, p); (resp.Error == nil) != confirmed {
			t.Fatal("only a confirmed commit can repeat its acknowledgement")
		}

		for _, mutate := range []func(*guestapi.IdleStopRequest){
			func(r *guestapi.IdleStopRequest) { r.Sequence++ },
			func(r *guestapi.IdleStopRequest) { r.ObserverEpoch++ },
			func(r *guestapi.IdleStopRequest) { r.BootID = "other" },
			func(r *guestapi.IdleStopRequest) { r.Fence = strings.Repeat("b", 64) },
		} {
			stale := p
			mutate(&stale)

			if resp := s.transitionIdle(t.Context(), req, stale); resp.Error == nil {
				t.Fatal("accepted an acknowledgement for a different fence")
			}
		}
	}
}
