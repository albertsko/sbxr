package agent

import (
	"math"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func FuzzClockAdjust(f *testing.F) {
	const issued = time.Second
	f.Add([]byte(`{"challenge":"fresh","host_unix_nano":1}`), int64(issued))
	f.Add([]byte(`{"challenge":"fresh","host_unix_nano":9223372036854775807}`), int64(issued+1))
	f.Add([]byte(`{"challenge":"fresh","host_unix_nano":1}`), int64(2*issued+1))
	f.Add([]byte(`{"challenge":"old","host_unix_nano":1}`), int64(issued))
	f.Fuzz(func(t *testing.T, raw []byte, now int64) {
		var params guestapi.ClockAdjustRequest
		if err := decodeParams(raw, &params); err != nil {
			return
		}

		c := clockState{challenge: "fresh", issued: issued}
		target, ok := c.consume(params, time.Duration(now))

		valid := params.Challenge == "fresh" && now >= int64(issued) && now <= int64(issued+time.Second) &&
			params.HostUnixNano > 0 && params.HostUnixNano <= math.MaxInt64-(now-int64(issued))
		if ok != valid || (ok && target-params.HostUnixNano != now-int64(issued)) {
			t.Fatal("unexpected sample validity or extrapolation")
		}

		if _, replayed := c.consume(params, time.Duration(now)); replayed {
			t.Fatal("accepted a replayed adjustment")
		}
	})
}
