package proto

import "encoding/json/jsontext"

const (
	WorkloadInitialize = "Workload.Initialize"
	WorkloadStatus     = "Workload.Status"
	WorkloadStop       = "Workload.Stop"
)

// Initialize carries the persisted VM config over the normal control channel.
type Initialize struct {
	CAPEM  []byte         `json:"ca_pem,omitzero"`
	Name   string         `json:"name"`
	Config jsontext.Value `json:"config"`
}

// Status distinguishes VM availability from the workload launch and exit disposition.
type Status struct {
	DockerError string `json:"docker_error,omitzero"`
	State       string `json:"state"`
	Workload    string `json:"workload"`
	Reason      string `json:"reason,omitzero"`
	ExitCode    *int   `json:"exit_code,omitzero"`
	Signal      string `json:"signal,omitzero"`
}
