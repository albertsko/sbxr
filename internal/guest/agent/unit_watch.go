package agent

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const systemdBus = "org.freedesktop.systemd1"

type unitWatcher struct {
	latest   atomic.Pointer[unitReading]
	baseline atomic.Pointer[map[string][sha256.Size]byte]
	sequence atomic.Uint64
	gaps     atomic.Uint64
}

type unitReading struct {
	value guestapi.UnitActivity
	at    time.Time
}

func (u *unitWatcher) observation() (guestapi.UnitActivity, bool) {
	reading := u.latest.Load()
	if reading == nil || time.Since(reading.at) > 3*time.Second {
		return guestapi.UnitActivity{}, false
	}

	return reading.value, true
}

func (s *Server) watchUnits(ctx context.Context) {
	baseline, err := readImageBaseline(ctx)
	if err != nil {
		s.logger.WarnContext(ctx, "guest unit image baseline unavailable", logKeyError, err)
		return
	}

	s.units.baseline.Store(&baseline)

	for ctx.Err() == nil {
		err := s.unitSubscription(ctx, baseline)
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

func (s *Server) unitSubscription(ctx context.Context, baseline map[string][sha256.Size]byte) error {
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
	baseline map[string][sha256.Size]byte,
) error {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()

	// A failed inventory invalidates evidence, not the D-Bus subscription.
	var failed bool

	refresh := func() {
		if err := s.refreshUnits(ctx, baseline); err != nil {
			s.units.latest.Store(nil)

			if !failed {
				s.units.sequence.Add(1)
				s.logger.WarnContext(ctx, "guest unit inventory unavailable", logKeyError, err)
			}

			failed = true

			return
		}

		failed = false
	}

	refresh()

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
				systemdBus + ".Manager.Reloading", systemdBus + ".Manager.UnitFilesChanged":
				s.units.latest.Store(nil)
				s.units.sequence.Add(1)
			case "org.freedesktop.DBus.Properties.PropertiesChanged":
				if unitIdentityChanged(signal) {
					s.units.latest.Store(nil)
					s.units.sequence.Add(1)
				}
			}
		case <-tick.C:
			refresh()
		}
	}
}

func unitIdentityChanged(signal *dbus.Signal) bool {
	if len(signal.Body) != 3 {
		return true
	}

	if signal.Body[0] != systemdBus+".Unit" {
		return false
	}

	changed, ok := signal.Body[1].(map[string]dbus.Variant)
	if !ok {
		return true
	}

	invalidated, ok := signal.Body[2].([]string)
	if !ok {
		return true
	}

	if slices.ContainsFunc(invalidated, isUnitIdentityProperty) {
		return true
	}

	for key := range changed {
		if isUnitIdentityProperty(key) {
			return true
		}
	}

	return false
}

func isUnitIdentityProperty(key string) bool {
	switch key {
	case "Id", "ActiveState", transientProperty, "NeedDaemonReload", fragmentProperty, sourceProperty, dropInProperty:
		return true
	default:
		return false
	}
}

func (s *Server) refreshUnits(ctx context.Context, baseline map[string][sha256.Size]byte) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	records, err := readUnits(ctx, s.config.Systemctl)
	if err != nil {
		return err
	}

	observation, err := s.classifyUnits(ctx, records, baseline)
	if err != nil {
		return err
	}

	previous := s.units.latest.Swap(&unitReading{value: observation, at: time.Now()})
	if previous != nil && previous.value != observation {
		s.units.sequence.Add(1)
	}

	return nil
}

// liveUnits rereads live unit identities and populations for a fence proof.
func (s *Server) liveUnits(ctx context.Context) (guestapi.UnitActivity, bool) {
	baseline := s.units.baseline.Load()
	if baseline == nil {
		return guestapi.UnitActivity{}, false
	}

	records, err := readUnits(ctx, s.config.Systemctl)
	if err != nil {
		return guestapi.UnitActivity{}, false
	}

	obs, err := s.classifyUnits(ctx, records, *baseline)

	return obs, err == nil
}

func (s *Server) classifyUnits(
	ctx context.Context,
	records []unitRecord,
	baseline map[string][sha256.Size]byte,
) (guestapi.UnitActivity, error) {
	population, err := populatedUnits(ctx, "/sys/fs/cgroup")
	if err != nil {
		return guestapi.UnitActivity{}, err
	}

	var observation guestapi.UnitActivity

	_, testImageErr := os.Stat("/usr/lib/systemd/system/sbxr-vm-ready.service")

	for _, record := range records {
		if !isWorkUnit(record.name) {
			continue
		}

		populated := population[record.name]
		delete(population, record.name)
		live := record.active || populated

		if record.pending {
			observation.Pending++
		}

		if live && record.transient {
			observation.Transient++
		}

		identity, known := baseline[record.name]

		changed := live && !record.transient && (!known || identity != record.identity)
		if changed {
			observation.Changed++
		}

		shell := populated && strings.HasPrefix(record.name, "sbxr-shell-") && strings.HasSuffix(record.name, ".scope")
		if record.pending || changed || live && record.transient || shell {
			observation.Count++

			if testImageErr == nil {
				const key = "classification"

				s.logger.InfoContext(ctx, "unit classification", key, fmt.Sprintf(
					"%s: transient=%t new=%t modified=%t pending_reload=%t populated=%t shell=%t", record.name,
					record.transient, !known, known && identity != record.identity, record.pending, populated, shell))
			}
		}
	}

	for name := range population {
		return guestapi.UnitActivity{}, fmt.Errorf("populated cgroup without a manager unit: %s", name)
	}

	return observation, nil
}

func isWorkUnit(name string) bool {
	switch filepath.Ext(name) {
	case ".scope":
		return name != "init.scope" // PID 1 owns this permanent manager scope.
	case ".service", ".socket", ".timer", ".path":
		return true
	default:
		return false
	}
}
