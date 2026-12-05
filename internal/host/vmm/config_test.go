package vmm

import (
	"encoding/json/v2"
	"errors"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestLoadConfig(t *testing.T) {
	t.Parallel()

	cfg := validConfig(t)

	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}

	got, err := LoadConfig(strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}

	if got.LibDir != cfg.LibDir || got.Disks[0] != cfg.Disks[0] {
		t.Errorf("LoadConfig() = %#v, want %#v", got, cfg)
	}
}

func TestLoadConfigRejectsUnknownMember(t *testing.T) {
	t.Parallel()

	_, err := LoadConfig(strings.NewReader(`{"unknown":true}`))
	if err == nil {
		t.Fatal("LoadConfig() error = nil, want an unknown-member error")
	}
}

func TestConfigValidate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		mutate  func(*Config)
		wantErr string
	}{
		{
			name:    "valid",
			mutate:  func(*Config) {},
			wantErr: "",
		},
		{
			name:    "relative library directory",
			mutate:  func(cfg *Config) { cfg.LibDir = "lib" },
			wantErr: "lib_dir must be an absolute path",
		},
		{
			name:    "bad kernel format",
			mutate:  func(cfg *Config) { cfg.KernelFormat = 9 },
			wantErr: "kernel_format must be 0 (raw) or 1 (ELF)",
		},
		{
			name:    "no CPUs",
			mutate:  func(cfg *Config) { cfg.CPUs = 0 },
			wantErr: "cpus must be greater than zero",
		},
		{
			name: "root writable",
			mutate: func(cfg *Config) {
				cfg.Disks[0].ReadOnly = false
			},
			wantErr: `root disk "sbxr-root" must be read-only`,
		},
		{
			name: "data read-only",
			mutate: func(cfg *Config) {
				cfg.Disks[1].ReadOnly = true
			},
			wantErr: `data disk "sbxr-data" must be read-write`,
		},
		{
			name: "same root and data path",
			mutate: func(cfg *Config) {
				cfg.Disks[1].Path = cfg.Disks[0].Path
			},
			wantErr: "root and data disks must use different paths",
		},
		{
			name: "unapproved MAC",
			mutate: func(cfg *Config) {
				cfg.NetFD = 3
				cfg.MAC = "02:00:00:00:00:01"
			},
			wantErr: "mac must be the fixed guest address",
		},
		{
			name: "MAC without network",
			mutate: func(cfg *Config) {
				cfg.MAC = GuestMAC
			},
			wantErr: "mac must be empty when net_fd is -1",
		},
		{
			name: "unapproved vsock port",
			mutate: func(cfg *Config) {
				cfg.VsockPorts[0].Port = 9999
			},
			wantErr: "is not a supported guest service port",
		},
		{
			name: "wrong vsock direction",
			mutate: func(cfg *Config) {
				cfg.VsockPorts[0].Listen = false
			},
			wantErr: "listen must be true for port 1024",
		},
		{
			name: "wrong vsock socket name",
			mutate: func(cfg *Config) {
				cfg.VsockPorts[0].Path = filepath.Join(filepath.Dir(cfg.VsockPorts[0].Path), "wrong.sock")
			},
			wantErr: "path must end in agent.sock for port 1024",
		},
		{
			name: "duplicate vsock port",
			mutate: func(cfg *Config) {
				cfg.VsockPorts = append(cfg.VsockPorts, cfg.VsockPorts[0])
			},
			wantErr: "duplicate vsock port 1024",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := validConfig(t)
			cfg.Disks = slices.Clone(cfg.Disks)
			cfg.VsockPorts = slices.Clone(cfg.VsockPorts)
			tt.mutate(&cfg)

			err := cfg.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() error = %v", err)
				}

				return
			}

			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate() error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestConfigValidateReportsIndependentErrors(t *testing.T) {
	t.Parallel()

	cfg := Config{NetFD: -1}

	err := cfg.Validate()
	for _, want := range []string{
		"lib_dir is empty",
		"kernel is empty",
		"initramfs is empty",
		"console_path is empty",
		"cpus must be greater than zero",
		"memory_mib must be greater than zero",
		"disks must contain exactly root and data",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Validate() error = %v, want it to contain %q", err, want)
		}
	}
}

func TestUnixSocketPathLimit(t *testing.T) {
	t.Parallel()

	if got := unixSocketPathLimit("darwin"); got != 104 {
		t.Errorf("unixSocketPathLimit(darwin) = %d, want 104", got)
	}

	if got := unixSocketPathLimit("linux"); got != 108 {
		t.Errorf("unixSocketPathLimit(linux) = %d, want 108", got)
	}

	if got := unixSocketPathLimit("plan9"); got != 0 {
		t.Errorf("unixSocketPathLimit(plan9) = %d, want 0", got)
	}
}

func TestKernelFormatForArchitecture(t *testing.T) {
	t.Parallel()

	tests := []struct {
		architecture string
		want         int
		wantOK       bool
	}{
		{architecture: "arm64", want: kernelFormatRaw, wantOK: true},
		{architecture: "amd64", want: kernelFormatELF, wantOK: true},
		{architecture: "riscv64", want: 0, wantOK: false},
	}
	for _, tt := range tests {
		t.Run(tt.architecture, func(t *testing.T) {
			t.Parallel()

			got, ok := kernelFormatForArchitecture(tt.architecture)
			if got != tt.want || ok != tt.wantOK {
				t.Errorf(
					"kernelFormatForArchitecture(%q) = (%d, %t), want (%d, %t)",
					tt.architecture,
					got,
					ok,
					tt.want,
					tt.wantOK,
				)
			}
		})
	}
}

func validConfig(t *testing.T) Config {
	t.Helper()

	dir := t.TempDir()

	kernelFormat, ok := kernelFormatForArchitecture(runtime.GOARCH)
	if !ok {
		t.Fatalf("unsupported test architecture %s", runtime.GOARCH)
	}

	return Config{
		LibDir:       filepath.Join(dir, "lib"),
		Kernel:       filepath.Join(dir, "kernel"),
		KernelFormat: kernelFormat,
		Initramfs:    filepath.Join(dir, "initramfs.cpio"),
		Cmdline:      "sbxr.data_init=blank",
		CPUs:         2,
		MemoryMiB:    2048,
		Disks: []Disk{
			{ID: RootBlockID, Path: filepath.Join(dir, "root.ext4"), ReadOnly: true},
			{ID: DataBlockID, Path: filepath.Join(dir, "data.ext4"), ReadOnly: false},
		},
		NetFD: -1,
		VsockPorts: []VsockPort{
			{Port: 1024, Path: filepath.Join(dir, "agent.sock"), Listen: true},
			{Port: 1025, Path: filepath.Join(dir, "host.sock"), Listen: false},
			{Port: 2375, Path: filepath.Join(dir, "docker.sock"), Listen: true},
		},
		ConsolePath: filepath.Join(dir, "console.log"),
	}
}

func TestConfigValidateReturnsJoinedErrors(t *testing.T) {
	t.Parallel()

	cfg := validConfig(t)
	cfg.CPUs = 0
	cfg.MemoryMiB = 0
	err := cfg.Validate()

	joined := interface{ Unwrap() []error }(nil)
	if !errors.As(err, &joined) {
		t.Fatalf("Validate() error type = %T, want a joined error", err)
	}
}
