package guestapi

const MethodDockerCancel Method = "Docker.Cancel"

// DockerSessionRequest identifies a Docker byte stream independently of its data transport.
type DockerSessionRequest struct {
	SessionID string `json:"session_id"`
}
