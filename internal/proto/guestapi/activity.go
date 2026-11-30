package guestapi

const (
	MethodActivity     = "Activity"
	ActivityVersion    = 1
	ActivityIncomplete = "incomplete_observation"
)

// GuestActivity is one scoped guest observation. Partial counts are not idle evidence.
type GuestActivity struct {
	Version       uint16      `json:"version"`
	BootID        string      `json:"boot_id"`
	ObserverEpoch uint64      `json:"observer_epoch"`
	Sequence      uint64      `json:"sequence"`
	Counts        GuestCounts `json:"counts"`
	Complete      bool        `json:"complete"`
	Reason        string      `json:"reason"`
}

type GuestCounts struct {
	Connections      uint32 `json:"guest_docker_connections"`
	Containers       uint32 `json:"containers"`
	Builds           uint32 `json:"builds"`
	BuildKitSessions uint32 `json:"buildkit_sessions"`
	Exec             uint32 `json:"exec"`
	Attach           uint32 `json:"attach"`
	HostShell        uint32 `json:"host_shell"`
}
