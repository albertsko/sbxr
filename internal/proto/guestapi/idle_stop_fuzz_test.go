package guestapi

import (
	"strings"
	"testing"
)

func FuzzIdleStopRequest(f *testing.F) {
	fuzzActivityFrame(f, IdleStopRequest{
		IdleIdentity: fenceSeedIdentity(),
		Token:        strings.Repeat("a", 64),
		Fence:        strings.Repeat("b", 64),
	})
}

func FuzzIdleStopResponse(f *testing.F) {
	fuzzActivityFrame(f, IdleStopResponse{
		IdleIdentity: fenceSeedIdentity(),
		Fence:        strings.Repeat("b", 64),
	})
}

func FuzzProxyGateRequest(f *testing.F) {
	fuzzActivityFrame(f, ProxyGateRequest{
		Method: MethodCommitIdleStop, Fence: strings.Repeat("b", 64), ObserverEpoch: 1, Sequence: 7,
	})
}

func fenceSeedIdentity() IdleIdentity {
	return IdleIdentity{Version: ActivityVersion, BootID: "fence-seed-boot", ObserverEpoch: 1, Sequence: 7}
}
