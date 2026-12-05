package agent

import (
	"errors"
	"math/bits"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

type observationSample struct {
	proxy, units, shells uint64
	counts               guestapi.GuestCounts
	complete             bool
}

// The collection gate serializes all writes, including guest fence checks.
type observationSequence struct {
	epoch   uint64
	value   uint64
	last    observationSample
	invalid bool
}

func (s *observationSequence) publish(epoch uint64, next observationSample) (uint64, error) {
	if epoch == 0 || epoch < s.epoch || next.proxy == 0 {
		return 0, errors.New("invalid observation identity")
	}

	if epoch != s.epoch {
		*s = observationSequence{epoch: epoch, value: 1, last: next, invalid: false}
		return s.value, nil
	}

	if s.invalid || next.proxy < s.last.proxy || next.units < s.last.units || next.shells < s.last.shells {
		s.invalid = true
		return 0, errors.New("observation source sequence regressed")
	}

	// Preserve event-driven mutations even if a workload starts and finishes
	// between samples. Inventoried counts can also change without any event.
	value := s.value
	for _, delta := range [...]uint64{
		next.proxy - s.last.proxy,
		next.units - s.last.units,
		next.shells - s.last.shells,
	} {
		sum, carry := bits.Add64(value, delta, 0)
		if carry != 0 {
			s.invalid = true
			return 0, errors.New("observation sequence exhausted")
		}

		value = sum
	}

	if value == s.value && (next.counts != s.last.counts || next.complete != s.last.complete) {
		value++
		if value == 0 {
			s.invalid = true
			return 0, errors.New("observation sequence exhausted")
		}
	}

	s.value, s.last = value, next

	return value, nil
}
