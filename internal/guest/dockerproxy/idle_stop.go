package dockerproxy

import (
	"os"
	"path/filepath"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

type proxyGate struct {
	fence     string
	epoch     uint64
	sequence  uint64
	expires   time.Time
	committed bool
}

// transition linearizes admission against the final inventory and event sequence.
func (o *activityObserver) transition(req guestapi.ProxyGateRequest, observed guestapi.GuestActivity) bool {
	o.mu.Lock()
	defer o.mu.Unlock()

	now := time.Now()

	if o.gate.committed || len(req.Fence) != 64 {
		return false
	}

	if !now.Before(o.gate.expires) {
		o.gate = proxyGate{}
	}

	if req.Method == guestapi.MethodAbortIdleStop && o.gate.fence == req.Fence {
		o.gate = proxyGate{}
		return true
	}

	if o.provenance != "" || !observed.Complete || !o.feed || observed.Counts != (guestapi.GuestCounts{}) ||
		req.ObserverEpoch != o.epoch || req.Sequence != o.sequence ||
		observed.ObserverEpoch != o.epoch || observed.Sequence != o.sequence || len(o.clients) != 0 || o.requests != 0 {
		return false
	}

	switch req.Method {
	case guestapi.MethodPrepareIdleStop:
		if o.gate.fence != "" {
			return false
		}

		o.gate = proxyGate{fence: req.Fence, epoch: o.epoch, sequence: o.sequence, expires: now.Add(3 * time.Second), committed: false}
	case guestapi.MethodCommitIdleStop:
		if o.gate.fence != req.Fence || o.gate.epoch != o.epoch || o.gate.sequence != o.sequence {
			return false
		}

		if err := os.Mkdir(filepath.Join(o.bootDir, "idle-committed"), 0o700); err != nil {
			return false
		}

		o.gate.committed = true
	default:
		return false
	}

	return true
}
