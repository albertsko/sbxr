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
	MethodPing     Method = "Ping"
	MethodInfo     Method = "Info"
	MethodShutdown Method = "Shutdown"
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
