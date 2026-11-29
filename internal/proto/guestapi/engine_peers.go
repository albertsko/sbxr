package guestapi

const MethodEnginePeers = "Activity.EnginePeers"

// EnginePeers counts observed non-proxy connections to the private socket.
type EnginePeers struct {
	Direct uint32 `json:"direct"`
}
