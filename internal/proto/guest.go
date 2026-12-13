// Package proto defines the private guest control protocol.
package proto

// Port is the owner's vsock port on CID 2.
// Each guest connection sends Hello, reads one Request, sends one Response,
// then closes. All messages are newline-delimited JSON. The guest reconnects
// after accepting each request, without waiting for the command to finish.
// The owner keeps its write side open until the response or cancellation.
const Port = 1024

const (
	OpExec   = "exec"
	OpStop   = "stop"
	OpLaunch = "launch"
	OpStatus = "status"
)

type Hello struct {
	Token string `json:"token"`
	Disk  bool   `json:"disk"` // /dev/vda mounted as the command root
}

type Request struct {
	CA         []byte   `json:"ca,omitempty"`
	SSH        bool     `json:"ssh,omitempty"`
	Op         string   `json:"op"`
	Args       []string `json:"args,omitempty"`
	Stdin      []byte   `json:"stdin,omitempty"`
	Env        []string `json:"env,omitempty"`
	User       string   `json:"user,omitempty"`
	WorkingDir string   `json:"working_dir,omitempty"`
	StopSignal string   `json:"stop_signal,omitempty"`
	Hostname   string   `json:"hostname,omitempty"`
}

type Response struct {
	SSH      bool   `json:"ssh,omitempty"`
	Workload string `json:"workload,omitempty"`
	Docker   bool   `json:"docker,omitempty"`
	Stdout   []byte `json:"stdout,omitempty"`
	Stderr   []byte `json:"stderr,omitempty"`
	ExitCode int    `json:"exit_code"`
	Error    string `json:"error,omitempty"`
}
