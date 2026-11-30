package api

//go:generate go tool enumer -type=HostState,ConfigStatus -linecomment -json -output=enums_enumer.go

// HostState is the lifecycle state of a host VM.
type HostState uint8

const (
	HostStateStopped  HostState = iota // stopped
	HostStateStarting                  // starting
	HostStateRunning                   // running
	HostStateStopping                  // stopping
	HostStateFailed                    // failed
	HostStateWaking                    // waking
)

// ConfigStatus is the state of a host VM's effective configuration.
type ConfigStatus uint8

const (
	ConfigStatusApplied        ConfigStatus = iota // applied
	ConfigStatusRejected                           // rejected
	ConfigStatusPendingRestart                     // pending_restart
)
