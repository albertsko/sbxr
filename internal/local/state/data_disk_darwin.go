package state

import "math"

func dataDiskDevice(device int32) uint64 {
	if device < 0 {
		// Preserve sign extension while making the nonnegative conversion range explicit.
		return math.MaxUint64 - uint64(^device&math.MaxInt32)
	}

	return uint64(device)
}
