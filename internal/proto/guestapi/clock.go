package guestapi

const (
	MethodDropCleanCache = "DropCleanCache"
	MethodClockSample    = "Clock.Sample"
	MethodClockAdjust    = "Clock.Adjust"
)

// ClockSampleRequest binds the sample to a guest boot, host capability and request nonce.
type ClockSampleRequest struct {
	BootID string `json:"boot_id"`
	Token  string `json:"token"`
	Nonce  string `json:"nonce"`
}

type ClockSampleResponse struct {
	Challenge string `json:"challenge"`
	BootID    string `json:"boot_id"`
	Nonce     string `json:"nonce"`
	UnixNano  int64  `json:"unix_nano"`
}

// ClockAdjustRequest names a single guest-issued sample and the host time at that sample.
type ClockAdjustRequest struct {
	BootID       string `json:"boot_id"`
	Token        string `json:"token"`
	Challenge    string `json:"challenge"`
	HostUnixNano int64  `json:"host_unix_nano"`
}

type ClockAdjustResponse struct {
	Challenge string `json:"challenge"`
}
