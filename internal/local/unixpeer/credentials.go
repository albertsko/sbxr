package unixpeer

// Identity contains kernel-authenticated Unix socket peer credentials.
type Identity struct {
	UID uint32
	PID int
}
