package guestapi

const MethodExecCancel Method = "Exec.Cancel"

// ExecCancelRequest cancels an active session through the control channel.
type ExecCancelRequest struct {
	SessionID string `json:"session_id"`
}
