package dockerproxy

import (
	"os"
	"path/filepath"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

type proxyGate struct {
	preparing bool
	proof     string
	fence     string
	epoch     uint64
	sequence  uint64
	expires   time.Time
	committed bool
}

func (o *activityObserver) reserve(fence string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()

	if len(fence) != 64 || o.gate.committed || time.Now().Before(o.gate.expires) ||
		o.requests != 0 || !o.feed || o.provenance != "" {
		return false
	}

	o.gate = proxyGate{
		fence:     fence,
		epoch:     o.epoch,
		sequence:  o.sequence,
		expires:   time.Now().Add(guestapi.IdlePrepareTimeout),
		committed: false,
		preparing: true,
		proof:     "",
	}

	return true
}

func (o *activityObserver) recordProof(req guestapi.ProxyGateRequest, a guestapi.GuestActivity) bool {
	o.mu.Lock()
	defer o.mu.Unlock()

	g := &o.gate
	if g.fence != req.Fence || g.committed || !time.Now().Before(g.expires) || !a.Complete ||
		a.Counts != (guestapi.GuestCounts{}) ||
		g.epoch != a.ObserverEpoch ||
		g.sequence != a.Sequence ||
		o.epoch != g.epoch ||
		o.sequence != g.sequence ||
		g.preparing != (req.Method == guestapi.ProxyInspectPrepare) {
		return false
	}

	g.proof = req.Method

	return true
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
		observed.ObserverEpoch != o.epoch || observed.Sequence != o.sequence || o.requests != 0 {
		return false
	}

	switch req.Method {
	case guestapi.MethodPrepareIdleStop:
		if o.gate.fence != req.Fence || !o.gate.preparing || o.gate.proof != guestapi.ProxyInspectPrepare {
			return false
		}

		o.gate.expires = now.Add(guestapi.IdleFenceLifetime)
		o.gate.preparing = false
		o.gate.proof = ""
	case guestapi.MethodCommitIdleStop:
		if o.gate.fence != req.Fence || o.gate.epoch != o.epoch || o.gate.sequence != o.sequence || o.gate.preparing ||
			o.gate.proof != guestapi.ProxyInspectCommit {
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
