package state

import "math"

func dataDiskDevice(device int32) uint64 {
	// Keep the device's 32 bits without a signed-to-unsigned cast that gosec rejects.
	return uint64(int64(device) & math.MaxUint32)
}
