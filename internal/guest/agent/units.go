package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

const unitProperties = "Id,FragmentPath,SourcePath,DropInPaths,Transient,ActiveState,NeedDaemonReload"

const (
	unitYes           = "yes"
	fragmentProperty  = "FragmentPath"
	sourceProperty    = "SourcePath"
	transientProperty = "Transient"
	dropInProperty    = "DropInPaths"
)

type unitRecord struct {
	name      string
	identity  [sha256.Size]byte
	active    bool
	pending   bool
	transient bool
}

func readUnits(ctx context.Context, systemctl string) ([]unitRecord, error) {
	cmd := exec.CommandContext(ctx, systemctl, "show", "--all", "--no-pager", "--property="+unitProperties,
		"*.service", "*.scope", "*.socket", "*.timer", "*.path")

	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("open unit inventory pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start unit inventory: %w", err)
	}

	const limit = 4 << 20

	raw, readErr := io.ReadAll(io.LimitReader(out, limit+1))
	closeErr := out.Close()

	if err := errors.Join(readErr, closeErr, cmd.Wait()); err != nil {
		return nil, fmt.Errorf("collect unit inventory: %w", err)
	}

	if len(raw) > limit || len(bytes.TrimSpace(raw)) == 0 {
		return nil, errors.New("invalid unit inventory size")
	}

	var units []unitRecord

	for block := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n\n") {
		rec, err := parseUnit(block)
		if err != nil {
			return nil, err
		}

		units = append(units, rec)
	}

	return units, nil
}

func parseUnit(block string) (unitRecord, error) {
	props := make(map[string]string)

	for line := range strings.SplitSeq(block, "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return unitRecord{}, errors.New("invalid unit inventory property")
		}

		props[key] = value
	}

	if props["Id"] == "" || props["ActiveState"] == "" || !isUnitBool(props[transientProperty]) ||
		!isUnitBool(props["NeedDaemonReload"]) {
		return unitRecord{}, errors.New("incomplete unit inventory")
	}

	identity, err := unitDigest(props, hashUnitFile)
	if err != nil {
		return unitRecord{}, err
	}

	return unitRecord{
		name: props["Id"], identity: identity,
		active:  props["ActiveState"] != "inactive" && props["ActiveState"] != "failed",
		pending: props["NeedDaemonReload"] == unitYes, transient: props[transientProperty] == unitYes,
	}, nil
}

func unitDigest(props map[string]string, hashFile func(string) ([sha256.Size]byte, error)) ([sha256.Size]byte, error) {
	digest := sha256.New()

	for _, key := range []string{"Id", transientProperty, fragmentProperty, sourceProperty, dropInProperty} {
		value, ok := props[key]
		if !ok {
			return [sha256.Size]byte{}, fmt.Errorf("unit inventory lacks %s", key)
		}

		_, _ = digest.Write([]byte(value + "\x00"))
		if value == "" || key == "Id" || key == transientProperty {
			continue
		}

		paths := []string{value}
		if key == dropInProperty {
			paths = strings.Fields(value)
		}

		for _, path := range paths {
			sum, err := hashFile(path)
			if err != nil {
				return [sha256.Size]byte{}, err
			}

			_, _ = digest.Write(sum[:])
		}
	}

	return [sha256.Size]byte(digest.Sum(nil)), nil
}

func isUnitBool(value string) bool { return value == unitYes || value == "no" }

func hashUnitFile(path string) ([sha256.Size]byte, error) {
	const limit = 1 << 20

	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return [sha256.Size]byte{}, fmt.Errorf("open unit identity: %w", err)
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return [sha256.Size]byte{}, fmt.Errorf("unavailable unit identity file %q", path)
	}

	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(raw) > limit {
		return [sha256.Size]byte{}, errors.New("unit identity read failed or exceeded limit")
	}

	return sha256.Sum256(raw), nil
}
