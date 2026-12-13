package proto

// OpStream switches from a single request to a full-duplex stream of JSON lines.
const OpStream = "stream"

// Frame starts with tty or pipe from the owner. The owner can then send stdin,
// eof, resize and signal. The guest sends stdout and stderr, then one exit.
// EOF ends input only. Closing the connection cancels the command group.
type Frame struct {
	Kind   string `json:"kind"`
	Data   []byte `json:"data,omitempty"`
	Code   int    `json:"code,omitempty"`
	Width  uint16 `json:"width,omitempty"`
	Height uint16 `json:"height,omitempty"`
}
