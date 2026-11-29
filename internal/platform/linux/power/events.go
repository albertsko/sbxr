// Package power observes Linux physical-host power changes.
package power

import (
	"errors"

	"github.com/godbus/dbus/v5"
)

//go:generate go tool enumer -type=Event -linecomment -output=events_enumer.go

const (
	loginService     = "org.freedesktop.login1"
	managerInterface = "org.freedesktop.login1.Manager"
	prepareSignal    = managerInterface + ".PrepareForSleep"
	dbusService      = "org.freedesktop.DBus"
	ownerSignal      = dbusService + ".NameOwnerChanged"
)

var (
	managerPath = dbus.ObjectPath("/org/freedesktop/login1")
	dbusPath    = dbus.ObjectPath("/org/freedesktop/DBus")
)

// Event identifies a physical-host power observation.
type Event uint8

const (
	EventSuspend      Event = iota // suspend
	EventResume                    // resume
	EventRefresh                   // refresh
	EventCoverageLost              // coverage_lost
)

type decodedSignal struct {
	event     Event
	reconnect bool
}

func decodeSignal(signal *dbus.Signal, owner string) (decodedSignal, error) {
	if signal == nil {
		return decodedSignal{}, errors.New("system bus delivered a nil signal")
	}

	switch signal.Name {
	case prepareSignal:
		return decodePrepareSignal(signal, owner)
	case ownerSignal:
		return decodeOwnerSignal(signal)
	default:
		return decodedSignal{}, errors.New("system bus delivered an unexpected signal")
	}
}

func decodePrepareSignal(signal *dbus.Signal, owner string) (decodedSignal, error) {
	if owner == "" ||
		signal.Sender != owner ||
		signal.Path != managerPath {
		return decodedSignal{}, errors.New("received untrusted logind PrepareForSleep signal")
	}

	if len(signal.Body) != 1 {
		return decodedSignal{}, errors.New("logind PrepareForSleep signal has an invalid body")
	}

	sleeping, ok := signal.Body[0].(bool)
	if !ok {
		return decodedSignal{}, errors.New("logind PrepareForSleep value is not a boolean")
	}

	if sleeping {
		return decodedSignal{event: EventSuspend, reconnect: false}, nil
	}

	return decodedSignal{event: EventResume, reconnect: false}, nil
}

func decodeOwnerSignal(signal *dbus.Signal) (decodedSignal, error) {
	if signal.Sender != dbusService || signal.Path != dbusPath {
		return decodedSignal{}, errors.New("received untrusted logind owner-change signal")
	}

	if len(signal.Body) != 3 {
		return decodedSignal{}, errors.New("logind owner-change signal has an invalid body")
	}

	name, nameOK := signal.Body[0].(string)
	_, oldOwnerOK := signal.Body[1].(string)
	_, newOwnerOK := signal.Body[2].(string)

	if !nameOK || !oldOwnerOK || !newOwnerOK || name != loginService {
		return decodedSignal{}, errors.New("logind owner-change values are invalid")
	}

	return decodedSignal{event: EventCoverageLost, reconnect: true}, nil
}
