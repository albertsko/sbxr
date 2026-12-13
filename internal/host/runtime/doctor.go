package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/albertsko/sbxr/internal/host/daemon"
	"github.com/albertsko/sbxr/internal/host/disk"
	"github.com/albertsko/sbxr/internal/host/vm"
)

type diagnosis struct {
	Version string `json:"version,omitempty"`
	Name    string `json:"name"`
	Status  string `json:"status"`
	PID     int    `json:"pid,omitempty"`
	Error   string `json:"error,omitempty"`
	Fix     string `json:"fix,omitempty"`
}

func (d *diagnosis) fail(err error, fix string) {
	d.Status, d.Error, d.Fix = "failed", err.Error(), fix
}

func (m manager) doctor(ctx context.Context, args []string, out io.Writer) error {
	if len(args) != 0 && !slices.Equal(args, []string{"--json"}) {
		return errors.New("usage: sbxr doctor [--json]")
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	files, err := bundled()
	if err == nil {
		err = files.check()
	}

	report := struct {
		Version           string      `json:"build_version"`
		ComponentsPresent bool        `json:"components_present"`
		Checks            []diagnosis `json:"checks"`
	}{Version: "dev", ComponentsPresent: err == nil, Checks: nil}
	if daemon.Version != "" {
		report.Version = daemon.Version
	}

	report.Checks = append(report.Checks, check("components", err, "Reinstall the sbxr bundle."))
	if err == nil {
		report.Checks = append(report.Checks, check("libkrun context", vm.Probe(files.library), "Reinstall the matching sbxr bundle."))
	}

	report.Checks = append(report.Checks, hostChecks(ctx)...)
	report.Checks = append(report.Checks, m.runtimeChecks(ctx)...)

	var failure error

	for _, d := range report.Checks {
		if d.Error != "" {
			failure = errors.New("doctor found problems")
			break
		}
	}

	if len(args) != 0 {
		return errors.Join(failure, json.NewEncoder(out).Encode(report))
	}

	var text strings.Builder
	fmt.Fprintf(&text, "sbxr build: %s\n", report.Version)

	for _, d := range report.Checks {
		fmt.Fprintf(&text, "%s: %s", d.Name, d.Status)

		if d.PID > 0 {
			fmt.Fprintf(&text, " (PID %d)", d.PID)
		}

		if d.Version != "" {
			fmt.Fprintf(&text, " %s", d.Version)
		}

		if d.Error != "" {
			fmt.Fprintf(&text, ": %s. %s", d.Error, d.Fix)
		}

		text.WriteByte('\n')
	}

	_, err = io.WriteString(out, text.String())

	return errors.Join(failure, err)
}

func check(name string, err error, fix string) diagnosis {
	var d diagnosis

	d.Name, d.Status = name, "ok"

	if err != nil {
		d.fail(err, fix)
	}

	return d
}

func hostChecks(ctx context.Context) []diagnosis {
	hv, err := exec.CommandContext(ctx, "/usr/sbin/sysctl", "-n", "kern.hv_support").Output()
	if err == nil && (runtime.GOARCH != "arm64" || strings.TrimSpace(string(hv)) != "1") {
		err = errors.New("hardware virtualization unavailable")
	}

	checks := []diagnosis{check("hypervisor", err, "Use an Apple silicon Mac with virtualization enabled.")}
	for _, tool := range []string{"mke2fs", "debugfs"} {
		_, err := disk.LookupTool(tool)
		checks = append(checks, check(tool, err, "Check the sbxr Homebrew dependency or PATH."))
	}

	dns, err := exec.CommandContext(ctx, "/usr/sbin/scutil", "--dns").Output()
	if err == nil && !strings.Contains(string(dns), "nameserver[") {
		err = errors.New("no DNS nameservers configured")
	}

	return append(checks, check("host DNS", err, "Check the DNS settings for your network."))
}

func privateDir(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("inspect %s: %w", path, err)
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode().Perm() != 0o700 || int(stat.Uid) != os.Getuid() {
		return fmt.Errorf("expected a private directory at %s", path)
	}

	return nil
}

func (m manager) runtimeChecks(ctx context.Context) []diagnosis {
	const permissions = "Check ownership and set directory permissions to 0700."

	dirErr := privateDir(m.dir)
	checks := []diagnosis{
		check("runtime directory", dirErr, permissions),
		check("state directory", privateDir(m.store.State), permissions),
		check("config directory", privateDir(m.store.Config), permissions),
	}

	names, err := m.store.List()
	checks = append(checks, check("VM list", err, permissions))

	active := false
	autostart := false

	for _, name := range names {
		_, settings, err := m.store.Load(name)
		autostart = autostart || (err == nil && settings.Autostart)

		if err == nil {
			var pending bool

			pending, err = m.store.Pending(name)
			if pending && err == nil {
				err = errors.New("unapplied edits")
			}
		}

		checks = append(checks, check(name+" config", err, "Review "+m.store.Path(name)+" and run sbxr config "+name+" --apply while stopped."))

		busy, err := m.store.Running(name)
		active = active || busy

		if dirErr == nil {
			checks = append(checks, probe(ctx, name+" owner", endpoint(m.dir, name), busy, err))
		}
	}

	checks = append(checks, check("login registration", m.store.CheckLogin(autostart), "Review settings and run sbxr config NAME --apply while stopped."))
	if dirErr == nil {
		d := probe(ctx, "daemon", filepath.Join(m.dir, "daemon.sock"), active, nil)
		if d.Status == "reachable" {
			d.Version, err = daemon.Inspect(ctx, m.dir)
			if err != nil {
				d.fail(err, "Check the running daemon version.")
			}
		}

		checks = append(checks, d)
	}

	return checks
}

func probe(ctx context.Context, name, path string, expected bool, lockErr error) diagnosis {
	const fix = "Retry after any start or edit finishes. Check runtime permissions and logs."

	var d diagnosis

	d.Name, d.Status = name, "absent"

	var dialer net.Dialer

	dialer.Timeout = time.Second

	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		// Owner exit can leave a stale socket even after a clean guest shutdown.
		absent := errors.Is(err, os.ErrNotExist)
		if errors.Is(err, syscall.ECONNREFUSED) {
			info, statErr := os.Lstat(path)
			absent = statErr == nil && info.Mode()&os.ModeSocket != 0
		}

		if expected || lockErr != nil || !absent {
			d.fail(errors.Join(lockErr, err), fix)
		}

		return d
	}

	defer func() { _ = conn.Close() }()

	d.Status = "reachable"
	d.PID = peerPID(conn)

	// The daemon sends a greeting before reading a VM name. Never send a start request.
	if name == "daemon" {
		deadline := time.Now().Add(time.Second)
		if limit, ok := ctx.Deadline(); ok && limit.Before(deadline) {
			deadline = limit
		}

		var greeting [1]byte
		if err = conn.SetReadDeadline(deadline); err == nil {
			_, err = io.ReadFull(conn, greeting[:])
		}

		if err == nil && greeting[0] != 1 {
			err = errors.New("invalid daemon greeting")
		}
	}

	if err = errors.Join(lockErr, err); err != nil {
		d.fail(err, fix)
	}

	return d
}

func peerPID(conn net.Conn) int {
	c, ok := conn.(*net.UnixConn)
	if !ok || runtime.GOOS != "darwin" {
		return 0
	}

	raw, err := c.SyscallConn()
	if err != nil {
		return 0
	}

	var pid int

	_ = raw.Control(func(fd uintptr) {
		// Darwin SOL_LOCAL, LOCAL_PEERPID. These constants are absent on Linux.
		pid, _ = unix.GetsockoptInt(int(fd), 0, 2)
	})

	return pid
}
