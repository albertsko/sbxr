package api

import (
	"errors"
	"time"
)

// DaemonStatusRequest requests daemon and host VM status.
type DaemonStatusRequest struct{}

// DaemonStatusResult describes the daemon and every known host VM.
type DaemonStatusResult struct {
	Version       string `json:"version"`
	PID           int    `json:"pid"`
	UptimeSeconds uint64 `json:"uptime_seconds"`
	Hosts         []Host `json:"hosts"`
}

// DaemonStopRequest requests an intentional daemon shutdown.
type DaemonStopRequest struct{}

// DaemonStopResult acknowledges an intentional daemon shutdown.
type DaemonStopResult struct {
	Accepted bool `json:"accepted"`
}

// HostCreateRequest requests creation of one host VM.
type HostCreateRequest struct {
	Name string `json:"name"`
}

// HostCreateResult describes the created host VM and Docker context.
type HostCreateResult struct {
	Host          Host   `json:"host"`
	DockerContext string `json:"docker_context"`
}

// HostListRequest requests all known host VMs.
type HostListRequest struct{}

// HostListResult contains all known host VMs.
type HostListResult struct {
	Hosts []Host `json:"hosts"`
}

// HostStatusRequest requests one host VM's status.
type HostStatusRequest struct {
	Name string `json:"name"`
}

// HostStatusResult contains one host VM's status.
type HostStatusResult struct {
	Host Host `json:"host"`
}

// HostStartRequest requests an explicit host VM start.
type HostStartRequest struct {
	Name string `json:"name"`
}

// HostStartResult contains the started host VM's status.
type HostStartResult struct {
	Host Host `json:"host"`
}

// HostStopRequest requests an explicit host VM stop.
type HostStopRequest struct {
	Name string `json:"name"`
}

// HostStopResult contains the stopped host VM's status.
type HostStopResult struct {
	Host Host `json:"host"`
}

// HostRemoveRequest requests permanent removal of one host VM.
type HostRemoveRequest struct {
	Name string `json:"name"`
}

// HostRemoveResult identifies the removed host VM.
type HostRemoveResult struct {
	Name string `json:"name"`
}

// HostUseRequest requests a new default host VM.
type HostUseRequest struct {
	Name string `json:"name"`
}

// HostUseResult identifies the new default host VM.
type HostUseResult struct {
	Name string `json:"name"`
}

// HostShellRequest requests a raw shell stream after the JSON-RPC response.
type HostShellRequest struct {
	Name    string `json:"name"`
	Rows    uint16 `json:"rows,omitzero"`
	Columns uint16 `json:"columns,omitzero"`
}

// HostShellResult acknowledges the switch to a raw shell stream.
type HostShellResult struct {
	Capability string `json:"capability"`
}

// HostShellResizeRequest changes a live PTY through a separate control connection.
type HostShellResizeRequest struct {
	Capability string `json:"capability"`
	Rows       uint16 `json:"rows"`
	Columns    uint16 `json:"columns"`
}

// Validate rejects malformed requests without including the capability in errors.
func (r HostShellResizeRequest) Validate() error {
	if r.Capability == "" || len(r.Capability) > 128 {
		return errors.New("invalid shell capability")
	}

	if r.Rows == 0 || r.Columns == 0 {
		return errors.New("terminal dimensions must be nonzero")
	}

	return nil
}

// ConfigWriteRequest requests a validated write below the sbxr config directory.
type ConfigWriteRequest struct {
	File    string `json:"file"`
	Content string `json:"content"`
	// ExpectedSHA256 is the hex SHA-256 of the file the edit started from.
	// When set, the daemon writes only if the current file still matches it.
	// An empty value means the file must not exist yet.
	ExpectedSHA256 string `json:"expected_sha256"`
	DryRun         bool   `json:"dry_run"`
}

// ConfigWriteResult contains the canonical unified diff for a config write.
type ConfigWriteResult struct {
	Changed bool   `json:"changed"`
	Diff    string `json:"diff"`
}

// ConfigStatusRequest requests effective config status for all host VMs.
type ConfigStatusRequest struct{}

// ConfigStatusResult contains effective config status for all host VMs.
type ConfigStatusResult struct {
	Hosts []HostConfigStatus `json:"hosts"`
}

// Host is the status summary shared by daemon and host methods.
type Host struct {
	Idle           IdleStatus      `json:"idle"`
	Name           string          `json:"name"`
	State          HostState       `json:"state"`
	ConfigStatus   ConfigStatus    `json:"config_status"`
	ConfigError    string          `json:"config_error,omitempty"`
	Failure        string          `json:"failure,omitempty"`
	CA             CAStatus        `json:"ca,omitzero"`
	PublishedPorts []PublishedPort `json:"published_ports,omitzero"`
	Processes      []VMProcess     `json:"processes,omitzero"`
}

// IdleStatus is a cached lifecycle observation, never a probe of the guest.
type IdleStatus struct {
	Phase              string     `json:"phase"`
	Reason             string     `json:"reason"`
	Activity           []Activity `json:"activity"`
	RemainingMS        *int64     `json:"remaining_ms"`
	Deadline           *time.Time `json:"deadline"`
	LastWakeAt         *time.Time `json:"last_wake_at"`
	LastWakeDurationMS *int64     `json:"last_wake_duration_ms"`
	LastAttempt        *string    `json:"last_attempt"`
}

type Activity struct {
	Kind  string `json:"kind"`
	Count uint32 `json:"count"`
}

// CAStatus describes one host VM's public CA lifecycle without private material.
type CAStatus struct {
	ActiveStore         string `json:"active_store,omitempty"`
	DesiredStore        string `json:"desired_store,omitempty"`
	Generation          uint64 `json:"generation,omitempty"`
	PublishedGeneration uint64 `json:"published_generation,omitempty"`
	Fingerprint         string `json:"fingerprint,omitempty"`
	Phase               string `json:"phase"`
	Reason              string `json:"reason,omitempty"`
	Fix                 string `json:"fix,omitempty"`
}

// HostConfigStatus is one host VM's effective config state.
type HostConfigStatus struct {
	Name     string       `json:"name"`
	Status   ConfigStatus `json:"status"`
	Error    string       `json:"error,omitempty"`
	Warnings []string     `json:"warnings,omitempty"`
}

// PublishedPort is one active physical-host loopback publication.
type PublishedPort struct {
	Protocol      string `json:"protocol"`
	HostPort      uint16 `json:"host_port"`
	ContainerPort uint16 `json:"container_port"`
	ContainerID   string `json:"container_id"`
	IPv6          bool   `json:"ipv6"`
}

// VMProcess is one physical-host process that belongs to a host VM.
type VMProcess struct {
	Name                string `json:"name"`
	PID                 int    `json:"pid"`
	ResidentMemoryBytes uint64 `json:"resident_memory_bytes"`
}
