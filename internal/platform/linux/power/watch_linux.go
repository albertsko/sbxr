package power

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	reconnectDelay  = time.Second
	signalQueueSize = 8
)

// Watch observes physical-host suspend and resume until ctx is canceled.
//
// Watch reconnects after system-bus and logind replacement. It reports lost
// coverage before retrying and reports refresh after each successful
// subscription. The callback must return promptly.
func Watch(ctx context.Context, onEvent func(Event)) error {
	if onEvent == nil {
		return errors.New("power event callback is nil")
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("watch power events: %w", err)
	}

	timer := time.NewTimer(reconnectDelay)
	defer timer.Stop()

	for {
		err := watchConnection(ctx, onEvent)
		if ctx.Err() != nil {
			return nil
		}
		if err == nil {
			return errors.New("logind power observer stopped without an error")
		}

		onEvent(EventCoverageLost)

		timer.Reset(reconnectDelay)

		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		}
	}
}

func watchConnection(ctx context.Context, onEvent func(Event)) (err error) {
	connection, err := dbus.ConnectSystemBus(dbus.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("connect to system bus: %w", err)
	}
	defer func() {
		err = errors.Join(err, connection.Close())
	}()

	signals := make(chan *dbus.Signal, signalQueueSize)
	connection.Signal(signals)
	defer connection.RemoveSignal(signals)

	prepareOptions := []dbus.MatchOption{
		dbus.WithMatchSender(loginService),
		dbus.WithMatchObjectPath(managerPath),
		dbus.WithMatchInterface(managerInterface),
		dbus.WithMatchMember("PrepareForSleep"),
	}
	if err := connection.AddMatchSignalContext(ctx, prepareOptions...); err != nil {
		return fmt.Errorf("subscribe to logind PrepareForSleep: %w", err)
	}

	ownerOptions := []dbus.MatchOption{
		dbus.WithMatchSender(dbusService),
		dbus.WithMatchObjectPath(dbusPath),
		dbus.WithMatchInterface(dbusService),
		dbus.WithMatchMember("NameOwnerChanged"),
		dbus.WithMatchArg(0, loginService),
	}
	if err := connection.AddMatchSignalContext(ctx, ownerOptions...); err != nil {
		return fmt.Errorf("subscribe to logind owner changes: %w", err)
	}

	owner, err := nameOwner(ctx, connection)
	if err != nil {
		return err
	}

	onEvent(EventRefresh)

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case signal, open := <-signals:
			if !open {
				return errors.New("system bus closed the logind signal channel")
			}

			decoded, err := decodeSignal(signal, owner)
			if err != nil {
				return err
			}

			onEvent(decoded.event)

			if decoded.reconnect {
				return errors.New("logind service owner changed")
			}
		}
	}
}

func nameOwner(ctx context.Context, connection *dbus.Conn) (string, error) {
	var owner string

	call := connection.BusObject().CallWithContext(
		ctx,
		"org.freedesktop.DBus.GetNameOwner",
		0,
		loginService,
	)
	if err := call.Store(&owner); err != nil {
		return "", fmt.Errorf("read logind bus owner: %w", err)
	}
	if owner == "" {
		return "", errors.New("logind bus owner is empty")
	}

	return owner, nil
}
