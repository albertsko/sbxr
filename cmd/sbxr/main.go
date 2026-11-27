// Command sbxr manages per-user Docker host VMs.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/albertsko/sbxr/internal/host"
	"github.com/albertsko/sbxr/internal/protocol"
	"github.com/spf13/cobra"
)

var (
	version  = "dev"
	errUsage = errors.New("usage")
)

func main() {
	err := run(os.Args[1:], os.Stdout, os.Stderr)
	os.Exit(exitCode(err, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) error {
	root := &cobra.Command{Use: "sbxr", Short: "Manage isolated Docker host VMs", Version: buildVersion(), SilenceErrors: true, SilenceUsage: true}
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.SetVersionTemplate("{{.Version}}\n")
	root.SetArgs(args)
	root.CompletionOptions.DisableDefaultCmd = true
	h := &cobra.Command{Use: "host", Short: "Manage host VMs"}
	list := &cobra.Command{Use: "list", Short: "List host VMs and Docker sockets", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		result, err := call(cmd.Context(), "host.list", protocol.Params{})
		if err != nil {
			return err
		}

		for _, h := range result {
			if h.Update {
				_, _ = fmt.Fprintf(stderr, "Host %s has a bundled guest OS update. Stop it and run sbxr host upgrade %s.\n", h.Name, h.Name)
			}
		}

		if err := json.NewEncoder(stdout).Encode(result); err != nil {
			return fmt.Errorf("write hosts: %w", err)
		}

		return nil
	}}

	h.AddCommand(hostSettingsCommand(stdout, stderr, false), hostSettingsCommand(stdout, stderr, true), list)

	const audit = "audit"
	for _, action := range []string{audit, "stop", "upgrade"} {
		h.AddCommand(&cobra.Command{Use: action + " NAME", Args: cobra.ExactArgs(1), Short: map[string]string{audit: "Read recent egress decisions", "stop": "Shut down the host VM", "upgrade": "Install the bundled guest OS and keep Docker data"}[action], RunE: func(cmd *cobra.Command, args []string) error {
			rows, err := call(cmd.Context(), "host."+action, byName(args[0]))
			if err != nil {
				return err
			}

			if len(rows) != 1 {
				return errors.New("invalid host result")
			}

			if action == audit {
				_, err = io.WriteString(stdout, rows[0].Audit)
			} else {
				err = json.NewEncoder(stdout).Encode(rows[0])
			}

			if err != nil {
				return fmt.Errorf("write result: %w", err)
			}

			return nil
		}})
	}

	var (
		endpoint string
		wait     bool
	)

	daemon := &cobra.Command{Use: "daemon", Short: "Run the per-user daemon", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		p, err := host.Locate()
		if err != nil {
			return fmt.Errorf("locate daemon: %w", err)
		}

		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()

		return host.Serve(ctx, p, endpoint, wait)
	}}
	daemon.Flags().BoolVar(&wait, "wait", false, "wait for the existing daemon to exit")
	daemon.Flags().StringVar(&endpoint, "otel-endpoint", "", "OTLP/HTTP metrics endpoint")

	service := &cobra.Command{Use: "service", Short: "Manage the per-user daemon service"}
	service.AddCommand(&cobra.Command{Use: "install", Args: cobra.NoArgs, Short: "Start the daemon at login and restart it after a crash", RunE: installService})
	root.AddCommand(h, daemon, service)

	if len(args) == 1 && args[0] == "-version" {
		root.SetArgs([]string{"--version"})
	}

	if err := root.Execute(); err != nil {
		return fmt.Errorf("command failed: %w", err)
	}

	return nil
}

func installService(cmd *cobra.Command, _ []string) error {
	if err := host.InstallService(cmd.Context()); err != nil {
		return fmt.Errorf("install user service: %w", err)
	}

	p, err := host.Locate()
	if err != nil {
		return fmt.Errorf("locate daemon: %w", err)
	}

	for range 100 {
		if ready(cmd.Context(), p.Control()) {
			return nil
		}

		time.Sleep(100 * time.Millisecond)
	}

	return errors.New("registered service did not open its control socket within 10 seconds")
}

func call(ctx context.Context, method string, params protocol.Params) ([]protocol.Host, error) {
	p, err := host.Locate()
	if err != nil {
		return nil, fmt.Errorf("locate daemon: %w", err)
	}

	if ready(ctx, p.Control()) {
		result, err := protocol.Call(ctx, p.Control(), method, params)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", method, err)
		}

		return result, nil
	}

	logFile, err := os.OpenFile(filepath.Join(p.Run, "daemon.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open daemon log: %w", err)
	}
	defer func() { _ = logFile.Close() }()

	cmd := exec.CommandContext(context.Background(), filepath.Join(p.Bin, "sbxr"), "daemon") //nolint:gosec // Use the installed executable path.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	cmd.Dir = p.Run

	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start daemon: %w", err)
	}

	if err := cmd.Process.Release(); err != nil {
		return nil, fmt.Errorf("detach daemon: %w", err)
	}

	for range 100 {
		if ready(ctx, p.Control()) {
			result, err := protocol.Call(ctx, p.Control(), method, params)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", method, err)
			}

			return result, nil
		}

		time.Sleep(50 * time.Millisecond)
	}

	return nil, fmt.Errorf("daemon did not start, see %s", logFile.Name())
}

func ready(ctx context.Context, path string) bool {
	var d net.Dialer

	c, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return false
	}

	_ = c.Close()

	return true
}

func exitCode(err error, stderr io.Writer) int {
	if err == nil {
		return 0
	}

	if errors.Is(err, errUsage) {
		return 2
	}

	_, _ = fmt.Fprintf(stderr, "sbxr: %v\n", err)

	return 1
}

func buildVersion() string {
	info, _ := debug.ReadBuildInfo()
	return resolveVersion(version, info)
}

func resolveVersion(linked string, info *debug.BuildInfo) string {
	if linked != "dev" || info == nil || info.Main.Version == "" || info.Main.Version == "(devel)" {
		return linked
	}

	return info.Main.Version
}

func hostSettingsCommand(stdout, stderr io.Writer, configure bool) *cobra.Command {
	var (
		ro, rw []string
		p      protocol.Params
	)

	action := "create"
	hint := "Create a host VM and its Docker context"

	if configure {
		action = "configure"
		hint = "Change a stopped host VM's resources or project directories"
	}

	create := &cobra.Command{Use: action + " NAME", Short: hint, Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		p.Name = args[0]

		if err := setShares(&p, ro, rw); err != nil {
			return err
		}

		if configure {
			if !cmd.Flags().Changed("cpus") {
				p.CPUs = 0
			}

			if !cmd.Flags().Changed("memory") {
				p.Memory = 0
			}

			if !cmd.Flags().Changed("idle-seconds") {
				p.IdleSeconds = 0
			}

			p.ReplaceShares = p.ReplaceShares || cmd.Flags().Changed("share-ro") || cmd.Flags().Changed("share-rw")
		}

		result, err := call(cmd.Context(), "host."+action, p)
		if err != nil {
			return err
		}

		if len(result) != 1 {
			return errors.New("daemon returned an invalid host count")
		}

		name := "sbxr-" + p.Name
		if !configure {
			if err := createContext(cmd.Context(), stderr, name, result[0].Socket); err != nil {
				return err
			}
		}

		_, err = fmt.Fprintln(stdout, name)
		if err != nil {
			return fmt.Errorf("write context name: %w", err)
		}

		return nil
	}}
	if configure {
		create.Flags().BoolVar(&p.ReplaceShares, "clear-shares", false, "remove all existing shares before applying these flags")
	}

	create.Flags().Uint32Var(&p.IdleSeconds, "idle-seconds", 300, "stop after this many idle seconds")
	create.Flags().StringArrayVar(&ro, "share-ro", nil, "read-only project directory (repeatable)")
	create.Flags().StringArrayVar(&rw, "share-rw", nil, "read-write project directory (repeatable)")
	create.Flags().Uint8Var(&p.CPUs, "cpus", 2, "virtual CPUs")

	defaultMemory := uint32(384)
	if runtime.GOOS == "darwin" {
		defaultMemory = 320
	}

	create.Flags().Uint32Var(&p.Memory, "memory", defaultMemory, "guest memory in MiB")

	return create
}

func byName(name string) protocol.Params { var p protocol.Params; p.Name = name; return p }

func createContext(ctx context.Context, stderr io.Writer, name, socket string) error {
	endpoint := "unix://" + socket
	check := exec.CommandContext(ctx, "docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}", name)

	existing, err := check.Output()
	if err == nil {
		if string(existing) != endpoint+"\n" {
			return fmt.Errorf("context %s already points to another endpoint", name)
		}
	} else {
		docker := exec.CommandContext(ctx, "docker", "context", "create", name, "--docker", "host="+endpoint)

		docker.Stderr = stderr
		if err := docker.Run(); err != nil {
			return fmt.Errorf("create Docker context: %w", err)
		}
	}

	return nil
}

func setShares(p *protocol.Params, ro, rw []string) error {
	for _, readOnly := range []bool{true, false} {
		paths := rw
		if readOnly {
			paths = ro
		}

		for _, path := range paths {
			abs, err := filepath.Abs(path)
			if err != nil {
				return fmt.Errorf("resolve project path: %w", err)
			}

			path, err = filepath.EvalSymlinks(abs)
			if err != nil {
				return fmt.Errorf("resolve project directory: %w", err)
			}

			p.Shares = append(p.Shares, protocol.Share{Path: path, ReadOnly: readOnly})
		}
	}

	return nil
}
