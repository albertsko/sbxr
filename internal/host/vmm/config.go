package vmm

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	RootBlockID = "sbxr-root"       // RootBlockID is the virtio-blk serial of the root image.
	DataBlockID = "sbxr-data"       // DataBlockID is the virtio-blk serial of the persistent data image.
	GuestMAC    = guestapi.GuestMAC // GuestMAC is the fixed guest Ethernet address.

	kernelFormatRaw = 0
	kernelFormatELF = 1
	osDarwin        = "darwin"
)

// Config contains every option needed to configure one libkrun VM.
type Config struct {
	LibDir      string      `json:"lib_dir"`
	Kernel      string      `json:"kernel"`
	Initramfs   string      `json:"initramfs"`
	Cmdline     string      `json:"cmdline"`
	CPUs        uint8       `json:"cpus"`
	MemoryMiB   uint32      `json:"memory_mib"`
	Disks       []Disk      `json:"disks"`
	NetFD       int         `json:"net_fd"`
	MAC         string      `json:"mac"`
	VsockPorts  []VsockPort `json:"vsock_ports"`
	ConsolePath string      `json:"console_path"`
}

// Disk describes one raw virtio-blk disk.
type Disk struct {
	ID       string `json:"id"`
	Path     string `json:"path"`
	ReadOnly bool   `json:"read_only"`
}

// VsockPort maps one allowed guest vsock port to a host unix socket.
type VsockPort struct {
	Port   uint32 `json:"port"`
	Path   string `json:"path"`
	Listen bool   `json:"listen"`
}

type vsockContract struct {
	listen bool
	socket string
}

var allowedVsockPorts = map[uint32]vsockContract{
	1026:                {listen: false, socket: "install.sock"},
	guestapi.AgentPort:  {listen: true, socket: guestapi.AgentSocketName},
	guestapi.HostPort:   {listen: false, socket: guestapi.HostSocketName},
	guestapi.DockerPort: {listen: true, socket: guestapi.DockerSocketName},
}

// LoadConfig decodes the JSON representation of Config.
func LoadConfig(r io.Reader) (Config, error) {
	var cfg Config
	if err := json.UnmarshalRead(r, &cfg, json.RejectUnknownMembers(true)); err != nil {
		return Config{}, fmt.Errorf("decode VMM config: %w", err)
	}

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}

	return cfg, nil
}

// Validate checks the platform-independent VMM configuration contract.
func (cfg Config) Validate() error {
	var errs []error

	errs = appendAbsolutePath(errs, "lib_dir", cfg.LibDir)
	errs = appendAbsolutePath(errs, "kernel", cfg.Kernel)
	errs = appendAbsolutePath(errs, "initramfs", cfg.Initramfs)
	errs = appendAbsolutePath(errs, "console_path", cfg.ConsolePath)

	if cfg.CPUs == 0 {
		errs = append(errs, errors.New("cpus must be greater than zero"))
	}

	if cfg.MemoryMiB == 0 {
		errs = append(errs, errors.New("memory_mib must be greater than zero"))
	}

	if strings.ContainsRune(cfg.Cmdline, 0) {
		errs = append(errs, errors.New("cmdline contains a NUL byte"))
	} else if _, err := BuildCmdline(cfg.Cmdline); err != nil {
		errs = append(errs, err)
	}

	errs = append(errs, validateDisks(cfg.Disks)...)
	errs = append(errs, validateNetwork(cfg.NetFD, cfg.MAC)...)

	errs = append(errs, validateVsockPorts(cfg.VsockPorts)...)
	if slices.Contains(strings.Fields(cfg.Cmdline), "sbxr.mode=install") {
		if cfg.NetFD != -1 || len(cfg.VsockPorts) != 1 || cfg.VsockPorts[0].Port != 1026 {
			errs = append(errs, errors.New("install mode requires only the install bridge and no network"))
		}
	} else {
		for _, port := range cfg.VsockPorts {
			if port.Port == 1026 {
				errs = append(errs, errors.New("install bridge requires install mode"))
			}
		}
	}

	return errors.Join(errs...)
}

func appendAbsolutePath(errs []error, name, path string) []error {
	switch {
	case path == "":
		return append(errs, fmt.Errorf("%s is empty", name))
	case strings.ContainsRune(path, 0):
		return append(errs, fmt.Errorf("%s contains a NUL byte", name))
	case !filepath.IsAbs(path):
		return append(errs, fmt.Errorf("%s must be an absolute path", name))
	default:
		return errs
	}
}

func validateDisks(disks []Disk) []error {
	if len(disks) != 1 {
		return []error{errors.New("disks must contain exactly one writable disk")}
	}

	var errs []error

	disk := disks[0]
	if disk.ID != RootBlockID {
		errs = append(errs, errors.New("disk id must be sbxr-root"))
	}

	if disk.ReadOnly {
		errs = append(errs, errors.New("disk must be writable"))
	}

	return appendAbsolutePath(errs, "disk path", disk.Path)
}

func validateNetwork(fd int, mac string) []error {
	if fd == -1 {
		if mac != "" {
			return []error{errors.New("mac must be empty when net_fd is -1")}
		}

		return nil
	}

	var errs []error
	if fd < 0 || int64(fd) > math.MaxInt32 {
		errs = append(errs, fmt.Errorf("net_fd must be -1 or a valid C int, got %d", fd))
	}

	parsed, err := net.ParseMAC(mac)
	if err != nil || len(parsed) != 6 {
		errs = append(errs, fmt.Errorf("mac must be a six-byte address, got %q", mac))
	} else if parsed.String() != GuestMAC {
		errs = append(errs, fmt.Errorf("mac must be the fixed guest address %s", GuestMAC))
	}

	return errs
}

func validateVsockPorts(ports []VsockPort) []error {
	var errs []error

	seen := make(map[uint32]bool, len(ports))
	for i, port := range ports {
		contract, ok := allowedVsockPorts[port.Port]
		if !ok {
			errs = append(
				errs,
				fmt.Errorf("vsock_ports[%d].port %d is not a supported guest service port", i, port.Port),
			)
		} else {
			if port.Listen != contract.listen {
				errs = append(
					errs,
					fmt.Errorf("vsock_ports[%d].listen must be %t for port %d", i, contract.listen, port.Port),
				)
			}

			if filepath.Base(port.Path) != contract.socket {
				errs = append(
					errs,
					fmt.Errorf("vsock_ports[%d].path must end in %s for port %d", i, contract.socket, port.Port),
				)
			}
		}

		if seen[port.Port] {
			errs = append(errs, fmt.Errorf("duplicate vsock port %d", port.Port))
		}

		seen[port.Port] = true

		errs = appendAbsolutePath(errs, fmt.Sprintf("vsock_ports[%d].path", i), port.Path)
		if limit := unixSocketPathLimit(runtime.GOOS); limit > 0 && len(port.Path)+1 > limit {
			errs = append(
				errs,
				fmt.Errorf("vsock_ports[%d].path exceeds the %d-byte %s unix socket limit", i, limit, runtime.GOOS),
			)
		}
	}

	return errs
}

func unixSocketPathLimit(goos string) int {
	switch goos {
	case osDarwin:
		return 104
	case "linux":
		return 108
	default:
		return 0
	}
}

func kernelFormatForArchitecture(goarch string) (int, bool) {
	switch goarch {
	case "arm64":
		return kernelFormatRaw, true
	case "amd64":
		return kernelFormatELF, true
	default:
		return 0, false
	}
}
