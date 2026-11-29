package power

import (
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/ebitengine/purego"
)

const libSystemPath = "/usr/lib/libSystem.B.dylib"

// ClockSample is one paired physical-host monotonic clock reading.
type ClockSample struct {
	Continuous time.Duration
	Awake      time.Duration
}

type machTimebaseInfo struct {
	numer uint32
	denom uint32
}

type clockAPI struct {
	handle uintptr

	machAbsoluteTime   func() uint64
	machContinuousTime func() uint64
	machTimebaseInfo   func(*machTimebaseInfo) int32
}

// ReadClocks reads suspend-inclusive and suspend-exclusive monotonic clocks.
func ReadClocks() (ClockSample, error) {
	api, err := openClockAPI()
	if err != nil {
		return ClockSample{}, err
	}

	sample, sampleErr := api.read()

	return sample, errors.Join(sampleErr, api.close())
}

func openClockAPI() (*clockAPI, error) {
	handle, err := purego.Dlopen(libSystemPath, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, fmt.Errorf("load libSystem at %s: %w", libSystemPath, err)
	}

	api := &clockAPI{
		handle:             handle,
		machAbsoluteTime:   nil,
		machContinuousTime: nil,
		machTimebaseInfo:   nil,
	}
	bindings := []struct {
		name   string
		target any
	}{
		{"mach_absolute_time", &api.machAbsoluteTime},
		{"mach_continuous_time", &api.machContinuousTime},
		{"mach_timebase_info", &api.machTimebaseInfo},
	}

	for _, binding := range bindings {
		address, err := purego.Dlsym(handle, binding.name)
		if err != nil {
			return nil, errors.Join(
				fmt.Errorf("load native clock symbol %s: %w", binding.name, err),
				api.close(),
			)
		}

		purego.RegisterFunc(binding.target, address)
	}

	return api, nil
}

func (api *clockAPI) read() (ClockSample, error) {
	var timebase machTimebaseInfo
	if code := api.machTimebaseInfo(&timebase); code != 0 {
		return ClockSample{}, fmt.Errorf("mach_timebase_info failed with code %#x", code)
	}

	if timebase.numer == 0 || timebase.denom == 0 {
		return ClockSample{}, errors.New("mach timebase is invalid")
	}

	awakeTicks := api.machAbsoluteTime()
	continuousTicks := api.machContinuousTime()

	awake, err := scaleMachTicks(awakeTicks, timebase)
	if err != nil {
		return ClockSample{}, fmt.Errorf("scale mach absolute time: %w", err)
	}

	continuous, err := scaleMachTicks(continuousTicks, timebase)
	if err != nil {
		return ClockSample{}, fmt.Errorf("scale mach continuous time: %w", err)
	}

	if continuous < awake {
		return ClockSample{}, errors.New("mach continuous time precedes absolute time")
	}

	return ClockSample{Continuous: continuous, Awake: awake}, nil
}

func (api *clockAPI) close() error {
	if err := purego.Dlclose(api.handle); err != nil {
		return fmt.Errorf("close libSystem: %w", err)
	}

	return nil
}

func scaleMachTicks(ticks uint64, timebase machTimebaseInfo) (time.Duration, error) {
	denominator := uint64(timebase.denom)
	numerator := uint64(timebase.numer)

	if denominator == 0 || numerator == 0 {
		return 0, errors.New("mach timebase is invalid")
	}

	whole := ticks / denominator
	remainder := ticks % denominator

	if whole > math.MaxInt64/numerator {
		return 0, errors.New("mach clock duration overflows")
	}

	nanoseconds := whole*numerator + remainder*numerator/denominator
	if nanoseconds > math.MaxInt64 {
		return 0, errors.New("mach clock duration overflows")
	}

	return time.Duration(nanoseconds), nil
}
