package cli

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/albertsko/sbxr/internal/local/paths"
)

// CheckStatus is the outcome of one doctor check.
type CheckStatus string

const (
	// CheckPass means the requirement is satisfied.
	CheckPass CheckStatus = "pass"
	// CheckFail means the requirement is not satisfied.
	CheckFail CheckStatus = "fail"
	// CheckSkipped means the requirement does not apply on this platform.
	CheckSkipped CheckStatus = "skipped"
)

// DoctorCheck is one physical-host diagnostic.
type DoctorCheck struct {
	Name        string      `json:"name"`
	Status      CheckStatus `json:"status"`
	Detail      string      `json:"detail"`
	Remediation string      `json:"remediation,omitempty"`
}

// DoctorReport is the Stage 2 physical-host diagnostic report.
type DoctorReport struct {
	Checks []DoctorCheck `json:"checks"`
}

// DoctorOptions configures physical-host checks.
type DoctorOptions struct {
	Dirs       paths.Dirs
	Executable string
	Environ    []string
	GOOS       string
}

// Doctor runs the Stage 2 physical-host checks.
func Doctor(ctx context.Context, options DoctorOptions) DoctorReport {
	goos := options.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}

	checks := []DoctorCheck{
		checkKVM(goos),
		checkHypervisorEntitlement(ctx, goos, options.Executable),
		checkKeychainHelper(goos),
		checkSocketPath(options.Dirs.Runtime),
		checkDockerContexts(options.Dirs.Runtime, options.Environ),
	}

	return DoctorReport{Checks: checks}
}

func checkKVM(goos string) DoctorCheck {
	const name = "kvm_access"

	if goos != "linux" {
		return DoctorCheck{
			Name:        name,
			Status:      CheckSkipped,
			Detail:      "/dev/kvm is required only on Linux",
			Remediation: "",
		}
	}

	file, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err != nil {
		return DoctorCheck{
			Name:        name,
			Status:      CheckFail,
			Detail:      err.Error(),
			Remediation: "grant this user read and write access to /dev/kvm",
		}
	}

	closeErr := file.Close()
	if closeErr != nil {
		return DoctorCheck{
			Name:        name,
			Status:      CheckFail,
			Detail:      closeErr.Error(),
			Remediation: "check /dev/kvm and retry",
		}
	}

	return DoctorCheck{
		Name:        name,
		Status:      CheckPass,
		Detail:      "/dev/kvm is readable and writable",
		Remediation: "",
	}
}

func checkHypervisorEntitlement(ctx context.Context, goos, executable string) DoctorCheck {
	const name = "hypervisor_entitlement"

	if goos != "darwin" {
		return DoctorCheck{
			Name:        name,
			Status:      CheckSkipped,
			Detail:      "the Hypervisor entitlement is required only on macOS",
			Remediation: "",
		}
	}

	if executable == "" {
		return DoctorCheck{
			Name:        name,
			Status:      CheckFail,
			Detail:      "running executable path is unavailable",
			Remediation: "run the signed sbxr binary",
		}
	}

	command := exec.CommandContext(
		ctx,
		"/usr/bin/codesign",
		"-d",
		"--entitlements",
		":-",
		"--xml",
		executable,
	)

	output, err := command.CombinedOutput()
	if err != nil {
		return DoctorCheck{
			Name:        name,
			Status:      CheckFail,
			Detail:      strings.TrimSpace(string(output)),
			Remediation: "build or install sbxr with the com.apple.security.hypervisor entitlement",
		}
	}

	if !hasHypervisorEntitlement(output) {
		return DoctorCheck{
			Name:        name,
			Status:      CheckFail,
			Detail:      "com.apple.security.hypervisor is missing or false",
			Remediation: "build or install sbxr with the com.apple.security.hypervisor entitlement",
		}
	}

	return DoctorCheck{
		Name:        name,
		Status:      CheckPass,
		Detail:      "com.apple.security.hypervisor is enabled",
		Remediation: "",
	}
}

func hasHypervisorEntitlement(data []byte) bool {
	key := []byte("<key>com.apple.security.hypervisor</key>")

	_, after, ok := bytes.Cut(data, key)
	if !ok {
		return false
	}

	remainder := bytes.TrimSpace(after)

	return bytes.HasPrefix(remainder, []byte("<true/>")) ||
		bytes.HasPrefix(remainder, []byte("<true />"))
}

func checkSocketPath(runtimeDir string) DoctorCheck {
	const name = "socket_path_length"

	socketPath := filepath.Join(runtimeDir, "daemon.sock")
	if err := paths.CheckSocketPath(socketPath); err != nil {
		return DoctorCheck{
			Name:        name,
			Status:      CheckFail,
			Detail:      err.Error(),
			Remediation: "shorten the sbxr runtime directory path",
		}
	}

	return DoctorCheck{
		Name:        name,
		Status:      CheckPass,
		Detail:      socketPath,
		Remediation: "",
	}
}

type dockerCLIConfig struct {
	CurrentContext string `json:"currentContext"`
}

type dockerContextMetadata struct {
	Name      string                           `json:"Name"`
	Endpoints map[string]dockerContextEndpoint `json:"Endpoints"`
}

type dockerContextEndpoint struct {
	Host string `json:"Host"`
}

func checkDockerContexts(runtimeDir string, environ []string) DoctorCheck {
	const name = "docker_context_conflicts"

	configDir, err := dockerConfigDir(environ)
	if err != nil {
		return failedDockerCheck(name, err)
	}

	current, err := readDockerCLIConfig(filepath.Join(configDir, "config.json"))
	if err != nil {
		return failedDockerCheck(name, err)
	}

	contexts, err := readDockerContexts(filepath.Join(configDir, "contexts", "meta"))
	if err != nil {
		return failedDockerCheck(name, err)
	}

	conflicts := dockerContextConflicts(runtimeDir, current, contexts)
	if len(conflicts) > 0 {
		return DoctorCheck{
			Name:        name,
			Status:      CheckFail,
			Detail:      strings.Join(conflicts, "; "),
			Remediation: "rename or remove the conflicting Docker context",
		}
	}

	return DoctorCheck{
		Name:        name,
		Status:      CheckPass,
		Detail:      "no conflicting sbxr Docker contexts",
		Remediation: "",
	}
}

func failedDockerCheck(name string, err error) DoctorCheck {
	return DoctorCheck{
		Name:        name,
		Status:      CheckFail,
		Detail:      err.Error(),
		Remediation: "repair the Docker CLI configuration and retry",
	}
}

func dockerConfigDir(environ []string) (string, error) {
	if configured := envValue(environ, "DOCKER_CONFIG"); configured != "" {
		if filepath.IsAbs(configured) {
			return filepath.Clean(configured), nil
		}

		absolute, err := filepath.Abs(configured)
		if err != nil {
			return "", fmt.Errorf("resolve DOCKER_CONFIG: %w", err)
		}

		return absolute, nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find Docker config directory: %w", err)
	}

	return filepath.Join(home, ".docker"), nil
}

func readDockerCLIConfig(path string) (string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf("read Docker CLI config %s: %w", path, err)
	}

	var config dockerCLIConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return "", fmt.Errorf("parse Docker CLI config %s: %w", path, err)
	}

	return config.CurrentContext, nil
}

func readDockerContexts(dir string) ([]dockerContextMetadata, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("read Docker contexts %s: %w", dir, err)
	}

	contexts := make([]dockerContextMetadata, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		path := filepath.Join(dir, entry.Name(), "meta.json")

		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read Docker context metadata %s: %w", path, err)
		}

		var metadata dockerContextMetadata
		if err := json.Unmarshal(data, &metadata); err != nil {
			return nil, fmt.Errorf("parse Docker context metadata %s: %w", path, err)
		}

		contexts = append(contexts, metadata)
	}

	slices.SortFunc(contexts, func(left, right dockerContextMetadata) int {
		return strings.Compare(left.Name, right.Name)
	})

	return contexts, nil
}

func dockerContextConflicts(
	runtimeDir, current string,
	contexts []dockerContextMetadata,
) []string {
	known := make(map[string]struct{}, len(contexts))
	conflicts := make([]string, 0)

	for _, metadata := range contexts {
		known[metadata.Name] = struct{}{}
		if !strings.HasPrefix(metadata.Name, "sbxr-") {
			continue
		}

		hostName := strings.TrimPrefix(metadata.Name, "sbxr-")
		endpoint := metadata.Endpoints["docker"].Host
		expected := "unix://" + filepath.Join(runtimeDir, "hosts", hostName, "docker.sock")

		if hostName == "" || endpoint != expected {
			conflicts = append(
				conflicts,
				fmt.Sprintf("%s points to %q, want %q", metadata.Name, endpoint, expected),
			)
		}
	}

	if strings.HasPrefix(current, "sbxr-") {
		if _, ok := known[current]; !ok {
			conflicts = append(conflicts, fmt.Sprintf("current context %s has no metadata", current))
		}
	}

	return conflicts
}

func envValue(environ []string, name string) string {
	prefix := name + "="
	for _, entry := range environ {
		if value, ok := strings.CutPrefix(entry, prefix); ok {
			return value
		}
	}

	return ""
}
