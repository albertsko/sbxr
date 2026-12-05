package e2e

import (
	"bytes"
	"regexp"
	"strconv"
	"testing"
	"time"
)

const clockTailLimit = 16 << 10

var stampPattern = regexp.MustCompile("\x1eSBXR_NS=([0-9]{19})\x1f")

type clockSample struct {
	guest, sent, received time.Time
}

// Both output streams use this same writer, so os/exec serializes Write calls.
type clockTranscript struct {
	tail                []byte
	ready               chan struct{}
	sample              chan clockSample
	sawReady, sawSample bool
}

func newClockTranscript() *clockTranscript {
	return &clockTranscript{
		tail:   make([]byte, 0, clockTailLimit),
		ready:  make(chan struct{}),
		sample: make(chan clockSample, 1),
	}
}

func (out *clockTranscript) Write(data []byte) (int, error) {
	size := len(data)
	for len(data) > 0 {
		n := min(len(data), clockTailLimit/2)
		if overflow := len(out.tail) + n - clockTailLimit; overflow > 0 {
			out.tail = append(out.tail[:0], out.tail[overflow:]...)
		}

		out.tail = append(out.tail, data[:n]...)
		data = data[n:]

		if !out.sawReady && bytes.Contains(out.tail, []byte("\x1eSBXR_READY\x1f")) {
			out.sawReady = true
			close(out.ready)
		}

		if out.sawReady && !out.sawSample {
			if match := stampPattern.FindSubmatch(out.tail); match != nil {
				if nanos, err := strconv.ParseInt(string(match[1]), 10, 64); err == nil {
					out.sawSample = true
					out.sample <- clockSample{guest: time.Unix(0, nanos), received: time.Now()}
				}
			}
		}
	}

	return size, nil
}

func TestClockTranscript(t *testing.T) {
	t.Parallel()

	out := newClockTranscript()
	write := func(data []byte) {
		n, err := out.Write(data)
		if err != nil || n != len(data) || len(out.tail) > clockTailLimit {
			t.Fatalf("write %d: n=%d err=%v tail=%d", len(data), n, err, len(out.tail))
		}
	}
	write([]byte(`printf '\036SBXR_READY\037\n'; printf '\036SBXR_NS=%s\037\n' "$(date +%s%N)"`))

	if out.sawReady || out.sawSample {
		t.Fatal("echoed shell input counted as output")
	}

	write(bytes.Repeat([]byte{'x'}, 3*clockTailLimit))

	for _, b := range []byte("\x1eSBXR_READY\x1f\r\n\x1eSBXR_NS=1796003752123456789") {
		write([]byte{b})
	}

	if !out.sawReady || out.sawSample {
		t.Fatal("incomplete timestamp counted as output or missed ready marker")
	}

	before := time.Now()

	write([]byte("\x1f\r\n"))

	select {
	case sample := <-out.sample:
		if sample.guest.UnixNano() != 1796003752123456789 || sample.received.Before(before) ||
			sample.received.After(time.Now()) {
			t.Fatalf("wrong completed timestamp: %+v", sample)
		}
	default:
		t.Fatal("missed fragmented timestamp at tail")
	}
}
