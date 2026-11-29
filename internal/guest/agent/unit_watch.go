package agent

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const systemdBus = "org.freedesktop.systemd1"

type unitWatcher struct {
	latest   atomic.Pointer[guestapi.UnitActivity]
	sequence atomic.Uint64
	gaps     atomic.Uint64
}

func (s *Server) watchUnits(ctx context.Context) {
	var baseline map[string][sha256.Size]byte

	for ctx.Err() == nil {
		err := s.unitSubscription(ctx, &baseline)
		s.units.latest.Store(nil)
		s.units.gaps.Add(1)
		s.units.sequence.Add(1)

		if ctx.Err() != nil {
			return
		}

		s.logger.WarnContext(ctx, "guest unit observation unavailable", logKeyError, err)

		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (s *Server) unitSubscription(ctx context.Context, baseline *map[string][sha256.Size]byte) error {
	conn, err := dbus.ConnectSystemBus(dbus.WithContext(ctx), dbus.WithSignalHandler(dbus.NewSequentialSignalHandler()))
	if err != nil {
		return fmt.Errorf("connect systemd observer: %w", err)
	}
	defer func() { _ = conn.Close() }()

	signals := make(chan *dbus.Signal, 128)

	conn.Signal(signals)
	defer conn.RemoveSignal(signals)

	if err := conn.AddMatchSignalContext(ctx, dbus.WithMatchSender(systemdBus)); err != nil {
		return fmt.Errorf("subscribe systemd signals: %w", err)
	}

	if err := conn.AddMatchSignalContext(ctx, dbus.WithMatchSender("org.freedesktop.DBus"),
		dbus.WithMatchMember("NameOwnerChanged"), dbus.WithMatchArg(0, systemdBus)); err != nil {
		return fmt.Errorf("watch systemd owner: %w", err)
	}

	manager := conn.Object(systemdBus, "/org/freedesktop/systemd1")
	if err := manager.CallWithContext(ctx, systemdBus+".Manager.Subscribe", 0).Err; err != nil {
		return fmt.Errorf("subscribe to unit changes: %w", err)
	}

	return s.reconcileUnitSignals(ctx, conn, signals, baseline)
}

func (s *Server) reconcileUnitSignals(ctx context.Context, conn *dbus.Conn, signals <-chan *dbus.Signal,
	baseline *map[string][sha256.Size]byte,
) error {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()

	if err := s.refreshUnits(ctx, baseline); err != nil {
		return err
	}

	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("watch units: %w", ctx.Err())
		case <-conn.Context().Done():
			return errors.New("systemd observer disconnected")
		case signal := <-signals:
			if signal == nil || signal.Name == "org.freedesktop.DBus.NameOwnerChanged" {
				return errors.New("systemd signal coverage lost")
			}

			switch signal.Name {
			case systemdBus + ".Manager.UnitNew", systemdBus + ".Manager.UnitRemoved",
				systemdBus + ".Manager.Reloading", systemdBus + ".Manager.UnitFilesChanged",
				"org.freedesktop.DBus.Properties.PropertiesChanged":
				s.units.latest.Store(nil)
				s.units.sequence.Add(1)
			}
		case <-tick.C:
			if err := s.refreshUnits(ctx, baseline); err != nil {
				return err
			}
		}
	}
}

func (s *Server) refreshUnits(ctx context.Context, baseline *map[string][sha256.Size]byte) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	records, err := readUnits(ctx, s.config.Systemctl)
	if err != nil {
		return err
	}

	if *baseline == nil {
		*baseline = make(map[string][sha256.Size]byte, len(records))
		for _, record := range records {
			(*baseline)[record.name] = record.identity
		}
	}

	var observation guestapi.UnitActivity

	for _, record := range records {
		if record.pending {
			observation.Pending++
		}

		if record.active && record.transient {
			observation.Transient++
		}

		identity, known := (*baseline)[record.name]
		changed := record.active && !record.transient && (!known || identity != record.identity)
		if changed {
			observation.Changed++
		}

		if record.pending || changed || record.active && record.transient {
			observation.Count++
		}
	}

	previous := s.units.latest.Swap(&observation)
	if previous != nil && *previous != observation {
		s.units.sequence.Add(1)
	}

	return nil
}
