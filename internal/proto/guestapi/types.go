package guestapi

import "encoding/json/jsontext"

type StreamKind string

const (
	StreamControl     StreamKind = "control"
	StreamShell       StreamKind = "shell"
	StreamShellResize StreamKind = "shell-resize"
)

// Hello is the first frame on every agent connection.
type Hello struct {
	Version uint16      `json:"version"`
	Stream  StreamKind  `json:"stream"`
	Shell   *ShellSetup `json:"shell,omitzero"`
}

// ShellSetup identifies a shell and sets its initial terminal size.
type ShellSetup struct {
	SessionID string `json:"session_id"`
	Rows      uint16 `json:"rows,omitzero"`
	Columns   uint16 `json:"columns,omitzero"`
}

// ShellResize changes the terminal size of an active shell.
type ShellResize struct {
	Rows    uint16 `json:"rows"`
	Columns uint16 `json:"columns"`
}

type ShellResizeResult struct {
	Error string `json:"error,omitempty"`
}

type Method string

const (
	MethodPing          Method = "Ping"
	MethodInfo          Method = "Info"
	MethodShutdown      Method = "Shutdown"
	MethodTrustSnapshot Method = "Trust.Snapshot"
	MethodTrustUpdate   Method = "Trust.Update"
	MethodTrustReport   Method = "Trust.Report"
)

const (
	MethodBindControl             = "Control.Bind"
	MethodBindControlCapabilities = "Control.BindCapabilities"
)

// BindControlRequest establishes the host capability for one guest boot.
type BindControlRequest struct {
	BootID string `json:"boot_id"`
	Token  string `json:"token"`
}

type BindControlResponse struct {
	Bound             bool `json:"bound"`
	DockerInputFrames bool `json:"docker_input_frames,omitzero"`
}

const (
	MethodPortsAdmit     = "Ports.Admit"
	MethodPortsCommit    = "Ports.Commit"
	MethodPortsAbort     = "Ports.Abort"
	MethodPortsRelease   = "Ports.Release"
	MethodPortsReconcile = "Ports.Reconcile"
)

// Request is one control call.
type Request struct {
	ID     uint64         `json:"id"`
	Method Method         `json:"method"`
	Params jsontext.Value `json:"params"`
}

// Response is one control result.
type Response struct {
	ID     uint64         `json:"id"`
	Result jsontext.Value `json:"result,omitzero"`
	Error  *ResponseError `json:"error,omitzero"`
}

type ResponseError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type PingRequest struct{}

type PingResponse struct {
	Message string `json:"message"`
}

type InfoRequest struct{}

type InfoResponse struct {
	BootID          string   `json:"boot_id"`
	KernelRelease   string   `json:"kernel_release"`
	SystemdState    string   `json:"systemd_state"`
	SystemdFailures []string `json:"systemd_failures,omitzero"`
	DockerReady     bool     `json:"docker_ready"`
}

type ShutdownRequest struct{}

type ShutdownResponse struct {
	Accepted bool `json:"accepted"`
}

// TrustSnapshot is the complete public trust state for the accepting host VM.
type TrustSnapshot struct {
	Generation uint64 `json:"generation"`
	CAPEM      []byte `json:"ca_pem"`
	Inject     bool   `json:"inject"`
}

// TrustSnapshotRequest requests this VM's current public trust snapshot.
type TrustSnapshotRequest struct{}

// TrustUpdateResponse acknowledges durable guest publication.
type TrustUpdateResponse struct {
	Generation        uint64   `json:"generation"`
	RestartContainers []string `json:"restart_containers,omitzero"`
}

// TrustReportRequest requests public trust metadata for one container.
type TrustReportRequest struct {
	ContainerID string `json:"container_id"`
}

// TrustReportResponse describes public trust injected into one container.
type TrustReportResponse struct {
	Generation uint64            `json:"generation"`
	Injected   []string          `json:"injected"`
	Skipped    map[string]string `json:"skipped"`
}

// PortProtocol identifies a Docker port binding's transport protocol.
type PortProtocol string

const (
	PortProtocolTCP PortProtocol = "tcp"
	PortProtocolUDP PortProtocol = "udp"
)

// PortRequest describes one requested Docker port binding.
type PortRequest struct {
	Protocol          PortProtocol `json:"protocol"`
	ContainerPort     uint16       `json:"container_port"`
	RequestedHostPort uint16       `json:"requested_host_port"`
}

// AdmittedPort describes one port bound by the physical-host daemon.
type AdmittedPort struct {
	Protocol      PortProtocol `json:"protocol"`
	ContainerPort uint16       `json:"container_port"`
	HostPort      uint16       `json:"host_port"`
}

// PortsAdmitRequest requests transactional physical-host port bindings.
type PortsAdmitRequest struct {
	RequestID string        `json:"request_id"`
	Ports     []PortRequest `json:"ports"`
}

// PortsAdmitResponse contains every admitted physical-host port.
type PortsAdmitResponse struct {
	Ports []AdmittedPort `json:"ports"`
}

// PortsCommitRequest assigns an admitted transaction to a Docker container.
type PortsCommitRequest struct {
	RequestID   string `json:"request_id"`
	ContainerID string `json:"container_id"`
}

// PortsCommitResponse acknowledges a committed port admission.
type PortsCommitResponse struct{}

// PortsAbortRequest releases an uncommitted port admission.
type PortsAbortRequest struct {
	RequestID string `json:"request_id"`
}

// PortsAbortResponse acknowledges an aborted port admission.
type PortsAbortResponse struct{}

// PortsReleaseRequest releases every admission owned by a Docker container.
type PortsReleaseRequest struct {
	ContainerID string `json:"container_id"`
}

// PortsReleaseResponse acknowledges released port admissions.
type PortsReleaseResponse struct{}

// PortsReconcileRequest identifies every container that still exists in dockerd.
type PortsReconcileRequest struct {
	ContainerIDs []string `json:"container_ids"`
}

// PortsReconcileResponse acknowledges admission reconciliation.
type PortsReconcileResponse struct{}
