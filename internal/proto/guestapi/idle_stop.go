package guestapi

import "time"

const (
	IdlePrepareTimeout    = 10 * time.Second
	IdleFenceLifetime     = 3 * time.Second
	ProxyReserveIdle      = "ReserveIdle"
	ProxyInspectPrepare   = "InspectIdlePrepare"
	ProxyInspectCommit    = "InspectIdleCommit"
	MethodPrepareIdleStop = "PrepareIdleStop"
	MethodCommitIdleStop  = "CommitIdleStop"
	MethodAbortIdleStop   = "AbortIdleStop"
)

// IdleIdentity identifies the observation against which the host made its decision.
type IdleIdentity struct {
	Version       uint16 `json:"version"`
	BootID        string `json:"boot_id"`
	ObserverEpoch uint64 `json:"observer_epoch"`
	Sequence      uint64 `json:"sequence"`
}

type IdleStopRequest struct {
	IdleIdentity
	Token string `json:"token"`
	Fence string `json:"fence,omitzero"`
}

type IdleStopResponse struct {
	IdleIdentity
	Fence string `json:"fence"`
}

// ProxyGateRequest is private agent/proxy IPC. An empty request reads activity.
type ProxyGateRequest struct {
	Method        string `json:"method,omitzero"`
	Fence         string `json:"fence,omitzero"`
	ObserverEpoch uint64 `json:"observer_epoch,omitzero"`
	Sequence      uint64 `json:"sequence,omitzero"`
}

type ProxyGateResponse struct {
	Accepted bool `json:"accepted"`
}
