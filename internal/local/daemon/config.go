package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/albertsko/sbxr/internal/local/config"
	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/logging"
	"github.com/albertsko/sbxr/internal/proto/api"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const yamlExtension = ".yaml"

func (daemon *Daemon) reconcile(ctx context.Context) error {
	if err := daemon.reloadAll(ctx); err != nil {
		return err
	}

	daemon.mu.Lock()

	hosts := make([]*host, 0, len(daemon.hosts))
	for _, actor := range daemon.hosts {
		hosts = append(hosts, actor)
	}
	daemon.mu.Unlock()

	var errs []error

	for _, actor := range hosts {
		if err := actor.adopt(ctx); err != nil {
			actor.logger.ErrorContext(ctx, "host VM adoption failed", logging.Err(err))
			errs = append(errs, fmt.Errorf("adopt host VM %q: %w", actor.name, err))
		}
	}

	return errors.Join(errs...)
}

func (daemon *Daemon) reloadLoop(ctx context.Context) {
	timer := time.NewTimer(daemon.reloadInterval)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			if err := daemon.reloadAll(ctx); err != nil {
				daemon.logger.WarnContext(ctx, "config reload failed", logging.Err(err))
			}

			timer.Reset(daemon.reloadInterval)
		}
	}
}

func (daemon *Daemon) reloadAll(ctx context.Context) error {
	daemon.reloadMu.Lock()
	defer daemon.reloadMu.Unlock()

	configNames, configErr := daemon.configHostNames()
	stateNames, stateErr := daemon.vms.Names(ctx)
	dnsErr := daemon.reloadDNSUpstreams(ctx)

	names := append(slices.Clone(configNames), stateNames...)
	slices.Sort(names)
	names = slices.Compact(names)

	var errs []error

	errs = append(errs, configErr, stateErr, dnsErr)

	for _, name := range names {
		actor, err := daemon.ensureHost(ctx, name)
		if err != nil {
			errs = append(errs, fmt.Errorf("create supervisor for host VM %q: %w", name, err))
			continue
		}

		effective, err := daemon.loadEffective(ctx, name, nil, nil, nil)
		if err != nil {
			actor.rejectConfig(err)
			continue
		}

		if hook := daemon.reloadLoaded.Load(); hook != nil {
			(*hook)()
		}

		if err := actor.applyConfig(effective); err != nil {
			actor.rejectConfig(err)
			errs = append(errs, fmt.Errorf("apply config for host VM %q: %w", name, err))
		}
	}

	return errors.Join(errs...)
}

func (daemon *Daemon) configHostNames() ([]string, error) {
	dir := filepath.Join(daemon.dirs.Config, "hosts")

	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return []string{}, nil
	}

	if err != nil {
		return nil, fmt.Errorf("list host VM configs: %w", err)
	}

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != yamlExtension {
			continue
		}

		name, err := config.ParseHostName(strings.TrimSuffix(entry.Name(), yamlExtension))
		if err != nil {
			return nil, fmt.Errorf("host VM config %s: %w", entry.Name(), err)
		}

		names = append(names, string(name))
	}

	slices.Sort(names)

	return names, nil
}

func (daemon *Daemon) loadEffective(
	ctx context.Context,
	name string,
	globalOverride *config.Document[config.GlobalConfig],
	hostOverride *config.Document[config.HostConfig],
	presetOverrides map[config.PresetName]*config.Document[config.PresetConfig],
) (config.EffectiveHost, error) {
	hostName, err := config.ParseHostName(name)
	if err != nil {
		return config.EffectiveHost{}, fmt.Errorf("parse host VM name %q: %w", name, err)
	}

	global := globalOverride
	if global == nil {
		global, err = config.NewGlobal(daemon.dirs.Config).Load(ctx)
		if err != nil {
			return config.EffectiveHost{}, fmt.Errorf("load global config: %w", err)
		}
	}

	hostDocument := hostOverride
	if hostDocument == nil {
		hostDocument, err = config.NewHosts(daemon.dirs.Config, daemon.dirs.State).Load(ctx, hostName)
		if err != nil {
			return config.EffectiveHost{}, fmt.Errorf("load host VM config %q: %w", name, err)
		}
	}

	presets := make(map[config.PresetName]*config.Document[config.PresetConfig], len(hostDocument.Value.Presets))
	builtinNames := config.BuiltinPresetNames()
	presetRepository := config.NewPresets(daemon.dirs.Config)

	for _, presetName := range hostDocument.Value.Presets {
		if override, ok := presetOverrides[presetName]; ok {
			presets[presetName] = override
			continue
		}

		var preset *config.Document[config.PresetConfig]
		if slices.Contains(builtinNames, presetName) {
			preset, err = presetRepository.Builtin(presetName)
		} else {
			preset, err = presetRepository.Load(ctx, presetName)
		}

		if err != nil {
			return config.EffectiveHost{}, fmt.Errorf("load preset %q: %w", presetName, err)
		}

		presets[presetName] = preset
	}

	effective, err := config.ResolveEffective(global, hostDocument, presets)
	if err != nil {
		return config.EffectiveHost{}, fmt.Errorf("resolve effective config for host VM %q: %w", name, err)
	}

	if _, err := compileHostPolicy(effective, 0, nil); err != nil {
		return config.EffectiveHost{}, err
	}

	return effective, nil
}

func (daemon *Daemon) createHost(ctx context.Context, name string) (api.HostCreateResult, error) {
	// Keep pending CA state private from supervisor recovery until creation or rollback finishes.
	daemon.hostInitMu.Lock()
	defer daemon.hostInitMu.Unlock()

	hostName, err := config.ParseHostName(name)
	if err != nil {
		return api.HostCreateResult{}, fmt.Errorf("parse host VM name %q: %w", name, err)
	}

	hostPath := filepath.Join(daemon.dirs.Config, "hosts", name+".yaml")
	if _, err := daemon.vms.Load(ctx, name); err == nil {
		return api.HostCreateResult{}, fmt.Errorf("%w: host VM %q already exists", errConflict, name)
	} else if !errors.Is(err, state.ErrNotFound) {
		return api.HostCreateResult{}, fmt.Errorf("inspect host VM state: %w", err)
	}

	hostRepository := config.NewHosts(daemon.dirs.Config, daemon.dirs.State)

	hostDocument, hostCreated, err := loadOrCreateHostDocument(ctx, hostRepository, hostName, hostPath)
	if err != nil {
		return api.HostCreateResult{}, err
	}

	globalRepository := config.NewGlobal(daemon.dirs.Config)
	global, err := globalRepository.Load(ctx)
	globalCreated := false

	if errors.Is(err, os.ErrNotExist) {
		defaultHost := hostName
		global, err = config.NewGlobalDocument(
			filepath.Join(daemon.dirs.Config, "config.yaml"),
			config.GlobalConfig{Version: config.CurrentVersion, DefaultHost: &defaultHost, Defaults: nil, DNS: nil},
		)
		globalCreated = true
	}

	if err != nil {
		removeCreatedHostConfig(hostCreated, hostPath)

		return api.HostCreateResult{}, fmt.Errorf("load or create global config: %w", err)
	}

	if !globalCreated && global.Value.DefaultHost == nil {
		global, err = config.EditGlobal(global, config.Edit{Path: "/default_host", Value: hostName, Delete: false})
		if err != nil {
			removeCreatedHostConfig(hostCreated, hostPath)

			return api.HostCreateResult{}, fmt.Errorf("set default host VM: %w", err)
		}
	}

	if globalCreated || global.Value.DefaultHost != nil && *global.Value.DefaultHost == hostName {
		if _, err := globalRepository.Write(ctx, global, false); err != nil {
			removeCreatedHostConfig(hostCreated, hostPath)

			return api.HostCreateResult{}, fmt.Errorf("write global config: %w", err)
		}
	}

	effective, err := daemon.loadEffective(ctx, name, global, hostDocument, nil)
	if err != nil {
		removeCreatedHostConfig(hostCreated, hostPath)

		return api.HostCreateResult{}, err
	}

	diskCap, err := parseByteSize(effective.Disk.Value)
	if err != nil || diskCap > math.MaxInt64 {
		removeCreatedHostConfig(hostCreated, hostPath)

		if err == nil {
			err = fmt.Errorf("data disk cap %s exceeds int64", effective.Disk.Value)
		}

		return api.HostCreateResult{}, err
	}

	identity, err := daemon.createDataDisk(ctx, name, int64(diskCap))
	if err != nil {
		removeCreatedHostConfig(hostCreated, hostPath)

		return api.HostCreateResult{}, fmt.Errorf("create host VM data disk: %w", err)
	}

	hostID, err := newHostID()
	if err != nil {
		_ = daemon.vms.Remove(ctx, name)

		removeCreatedHostConfig(hostCreated, hostPath)

		return api.HostCreateResult{}, err
	}

	initialState := state.VM{
		HostID:                hostID,
		DataDiskInit:          &identity,
		CAProvisionPending:    true,
		CAProvisionStore:      string(effective.CAKeyStore.Value),
		Generation:            1,
		CAPublishedGeneration: 0,
		DesiredRunning:        false,
		GuestBootID:           "",
		Processes:             []state.ProcessIdentity{},
	}
	if err := daemon.vms.Write(ctx, name, initialState); err != nil {
		_ = daemon.vms.Remove(ctx, name)

		removeCreatedHostConfig(hostCreated, hostPath)

		return api.HostCreateResult{}, fmt.Errorf("write initial host VM state: %w", err)
	}

	hostPaths, err := daemon.vms.Paths(name)
	if err != nil {
		_ = daemon.vms.Remove(ctx, name)

		removeCreatedHostConfig(hostCreated, hostPath)

		return api.HostCreateResult{}, fmt.Errorf("resolve host VM state paths: %w", err)
	}

	if err := provisionCA(ctx, hostPaths, hostID, effective.CAKeyStore.Value); err != nil {
		_ = cleanupProvisionedCA(context.WithoutCancel(ctx), hostPaths, hostID)
		_ = daemon.vms.Remove(ctx, name)

		removeCreatedHostConfig(hostCreated, hostPath)

		return api.HostCreateResult{}, err
	}

	initialState.CAProvisionPending = false
	initialState.CAProvisionStore = ""

	if err := daemon.vms.Write(ctx, name, initialState); err != nil {
		_ = cleanupProvisionedCA(context.WithoutCancel(ctx), hostPaths, hostID)
		_ = daemon.vms.Remove(ctx, name)

		removeCreatedHostConfig(hostCreated, hostPath)

		return api.HostCreateResult{}, fmt.Errorf("complete host VM CA provision transition: %w", err)
	}

	actor, err := daemon.ensureHostLocked(ctx, name)
	if err != nil {
		_ = cleanupProvisionedCA(context.WithoutCancel(ctx), hostPaths, hostID)
		_ = daemon.vms.Remove(ctx, name)

		removeCreatedHostConfig(hostCreated, hostPath)

		return api.HostCreateResult{}, err
	}

	if err := actor.initializeCreatedState(ctx, initialState); err != nil {
		_ = actor.removeCA(context.WithoutCancel(ctx))
		_ = actor.close()

		daemon.removeHost(name)

		_ = daemon.vms.Remove(ctx, name)

		removeCreatedHostConfig(hostCreated, hostPath)

		return api.HostCreateResult{}, err
	}

	if err := actor.applyConfig(effective); err != nil {
		_ = actor.removeCA(context.WithoutCancel(ctx))
		_ = actor.close()

		daemon.removeHost(name)

		_ = daemon.vms.Remove(ctx, name)

		removeCreatedHostConfig(hostCreated, hostPath)

		return api.HostCreateResult{}, err
	}

	dockerPath := filepath.Join(daemon.dockerRuntimeDir(name), guestapi.DockerSocketName)
	if err := daemon.hooks.CreateDockerContext(ctx, name, "unix://"+dockerPath); err != nil {
		_ = actor.removeCA(context.WithoutCancel(ctx))
		_ = actor.close()

		daemon.removeHost(name)

		_ = daemon.vms.Remove(ctx, name)

		removeCreatedHostConfig(hostCreated, hostPath)

		return api.HostCreateResult{}, fmt.Errorf("create Docker context: %w", err)
	}

	return api.HostCreateResult{
		Host:          actor.status(),
		DockerContext: "sbxr-" + name,
	}, nil
}

func (daemon *Daemon) createDataDisk(ctx context.Context, name string, capBytes int64) (state.DataDiskIdentity, error) {
	dataDisk, err := daemon.vms.CreateDataDisk(ctx, name, capBytes)
	if err != nil {
		return state.DataDiskIdentity{}, fmt.Errorf("create data disk: %w", err)
	}

	identity, err := state.DataDiskIdentityOf(dataDisk)
	if err != nil {
		_ = os.Remove(dataDisk)

		return state.DataDiskIdentity{}, fmt.Errorf("identify host VM data disk: %w", err)
	}

	return identity, nil
}

func removeCreatedHostConfig(created bool, path string) {
	if created {
		_ = os.Remove(path)
	}
}

func loadOrCreateHostDocument(
	ctx context.Context,
	repository config.Hosts,
	hostName config.HostName,
	hostPath string,
) (*config.Document[config.HostConfig], bool, error) {
	hostDocument, err := repository.Load(ctx, hostName)
	if err == nil {
		return hostDocument, false, nil
	}

	if !errors.Is(err, os.ErrNotExist) {
		return nil, false, fmt.Errorf("load preexisting host VM config: %w", err)
	}

	hostDocument, err = config.NewHostDocument(hostPath, config.NewHostConfig())
	if err != nil {
		return nil, false, fmt.Errorf("create host VM config document: %w", err)
	}

	if _, err := repository.Write(ctx, hostName, hostDocument, false); err != nil {
		return nil, false, fmt.Errorf("write host VM config: %w", err)
	}

	return hostDocument, true, nil
}

func (daemon *Daemon) removeHostVM(ctx context.Context, name string) (api.HostRemoveResult, error) {
	actor, ok := daemon.host(name)
	if !ok {
		return api.HostRemoveResult{}, fmt.Errorf("%w: host VM %q", errNotFound, name)
	}

	if err := actor.stop(ctx); err != nil {
		return api.HostRemoveResult{}, err
	}

	if err := daemon.hooks.RemoveDockerContext(ctx, name); err != nil {
		return api.HostRemoveResult{}, fmt.Errorf("remove Docker context: %w", err)
	}

	if err := actor.removeCA(ctx); err != nil {
		return api.HostRemoveResult{}, err
	}

	if err := actor.close(); err != nil {
		return api.HostRemoveResult{}, err
	}

	if err := os.Remove(filepath.Join(daemon.dirs.Config, "hosts", name+".yaml")); err != nil &&
		!errors.Is(err, os.ErrNotExist) {
		return api.HostRemoveResult{}, fmt.Errorf("remove host VM config: %w", err)
	}

	if err := daemon.vms.Remove(ctx, name); err != nil {
		return api.HostRemoveResult{}, fmt.Errorf("remove host VM state: %w", err)
	}

	if err := os.RemoveAll(daemon.vmRuntimeDir(name)); err != nil {
		return api.HostRemoveResult{}, fmt.Errorf("remove host VM runtime: %w", err)
	}

	if err := os.RemoveAll(daemon.dockerRuntimeDir(name)); err != nil {
		return api.HostRemoveResult{}, fmt.Errorf("remove Docker runtime: %w", err)
	}

	daemon.removeHost(name)

	return api.HostRemoveResult{Name: name}, nil
}

func (daemon *Daemon) useHost(ctx context.Context, name string) (api.HostUseResult, error) {
	if _, ok := daemon.host(name); !ok {
		return api.HostUseResult{}, fmt.Errorf("%w: host VM %q", errNotFound, name)
	}

	hostName, err := config.ParseHostName(name)
	if err != nil {
		return api.HostUseResult{}, fmt.Errorf("parse host VM name %q: %w", name, err)
	}

	repository := config.NewGlobal(daemon.dirs.Config)

	global, err := repository.Load(ctx)
	if err != nil {
		return api.HostUseResult{}, fmt.Errorf("load global config: %w", err)
	}

	edited, err := config.EditGlobal(global, config.Edit{Path: "/default_host", Value: hostName, Delete: false})
	if err != nil {
		return api.HostUseResult{}, fmt.Errorf("set default host VM: %w", err)
	}

	if _, err := repository.Write(ctx, edited, false); err != nil {
		return api.HostUseResult{}, fmt.Errorf("write global config: %w", err)
	}

	if err := daemon.reloadAll(ctx); err != nil {
		return api.HostUseResult{}, err
	}

	return api.HostUseResult{Name: name}, nil
}

func (daemon *Daemon) configStatus() api.ConfigStatusResult {
	daemon.mu.Lock()

	hosts := make([]*host, 0, len(daemon.hosts))
	for _, actor := range daemon.hosts {
		hosts = append(hosts, actor)
	}
	daemon.mu.Unlock()

	result := api.ConfigStatusResult{Hosts: make([]api.HostConfigStatus, 0, len(hosts))}
	for _, actor := range hosts {
		status := actor.status()
		result.Hosts = append(result.Hosts, api.HostConfigStatus{
			Name:     status.Name,
			Status:   status.ConfigStatus,
			Error:    status.ConfigError,
			Warnings: actor.configWarnings(),
		})
	}

	slices.SortFunc(result.Hosts, func(left, right api.HostConfigStatus) int {
		return stringsCompare(left.Name, right.Name)
	})

	return result
}

// configWarnings reports applied settings that load but probably do not do what the user meant.
func (actor *host) configWarnings() []string {
	actor.mu.Lock()
	defer actor.mu.Unlock()

	if actor.effective == nil {
		return nil
	}

	var warnings []string

	for _, credential := range actor.effective.Credentials.Value {
		if config.HasBracedSecret(credential.Template) {
			warnings = append(warnings, fmt.Sprintf(
				"credential %q template %s; re-add the credential",
				credential.Name,
				config.BracedSecretMessage,
			))
		}
	}

	return warnings
}

func (daemon *Daemon) writeConfig(ctx context.Context, request api.ConfigWriteRequest) (api.ConfigWriteResult, error) {
	relative := filepath.Clean(filepath.FromSlash(request.File))
	if request.File == "" || filepath.IsAbs(relative) || relative == "." ||
		strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return api.ConfigWriteResult{}, fmt.Errorf(
			"config file must be config.yaml, hosts/<name>.yaml, or presets/<name>.yaml",
		)
	}

	path := filepath.Join(daemon.dirs.Config, relative)
	if err := verifyExpectedDigest(path, request.ExpectedSHA256); err != nil {
		return api.ConfigWriteResult{}, err
	}

	var (
		diff string
		err  error
	)

	switch {
	case relative == "config.yaml":
		diff, err = daemon.writeGlobalCandidate(ctx, path, []byte(request.Content), request.DryRun)
	case filepath.Dir(relative) == "hosts" && filepath.Ext(relative) == yamlExtension:
		name := strings.TrimSuffix(filepath.Base(relative), yamlExtension)
		diff, err = daemon.writeHostCandidate(ctx, path, name, []byte(request.Content), request.DryRun)
	case filepath.Dir(relative) == "presets" && filepath.Ext(relative) == yamlExtension:
		name := strings.TrimSuffix(filepath.Base(relative), yamlExtension)
		diff, err = daemon.writePresetCandidate(ctx, path, name, []byte(request.Content), request.DryRun)
	default:
		err = fmt.Errorf("config file must be config.yaml, hosts/<name>.yaml, or presets/<name>.yaml")
	}

	if err != nil {
		return api.ConfigWriteResult{}, err
	}

	if !request.DryRun {
		if err := daemon.reloadAll(ctx); err != nil {
			return api.ConfigWriteResult{}, err
		}
	}

	return api.ConfigWriteResult{Changed: diff != "", Diff: diff}, nil
}

func verifyExpectedDigest(path, expected string) error {
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if expected != "" {
			return fmt.Errorf("%w: config file %s does not exist", errConflict, path)
		}

		return nil
	case err != nil:
		return fmt.Errorf("read config file for expected hash: %w", err)
	}

	if expected == "" {
		return fmt.Errorf("%w: config file %s already exists", errConflict, path)
	}

	expectedBytes, err := hex.DecodeString(expected)
	if err != nil || len(expectedBytes) != sha256.Size {
		return fmt.Errorf("expected_sha256 must contain 64 hexadecimal characters")
	}

	actual := sha256.Sum256(data)
	if !slices.Equal(expectedBytes, actual[:]) {
		return fmt.Errorf("%w: config file %s changed since it was read", errConflict, path)
	}

	return nil
}

func (daemon *Daemon) writeGlobalCandidate(ctx context.Context, path string, data []byte, dryRun bool) (string, error) {
	candidate, err := config.ParseGlobal(path, data)
	if err != nil {
		return "", fmt.Errorf("parse global config candidate: %w", err)
	}

	names, err := daemon.configHostNames()
	if err != nil {
		return "", fmt.Errorf("load or create global config document: %w", err)
	}

	for _, name := range names {
		if _, err := daemon.loadEffective(ctx, name, candidate, nil, nil); err != nil {
			return "", err
		}
	}

	repository := config.NewGlobal(daemon.dirs.Config)

	document, err := repository.Load(ctx)
	if errors.Is(err, os.ErrNotExist) {
		document, err = config.NewGlobalDocument(path, candidate.Value)
	}

	if err != nil {
		return "", fmt.Errorf("load or create global config document: %w", err)
	}

	document.Node = candidate.Node

	diff, err := repository.Write(ctx, document, dryRun)
	if err != nil {
		return "", fmt.Errorf("write global config candidate: %w", err)
	}

	return diff, nil
}

func (daemon *Daemon) writeHostCandidate(
	ctx context.Context,
	path, name string,
	data []byte,
	dryRun bool,
) (string, error) {
	hostName, err := config.ParseHostName(name)
	if err != nil {
		return "", fmt.Errorf("parse host VM name %q: %w", name, err)
	}

	candidate, err := config.ParseHost(path, data)
	if err != nil {
		return "", fmt.Errorf("parse host VM config candidate: %w", err)
	}

	if _, err := daemon.loadEffective(ctx, name, nil, candidate, nil); err != nil {
		return "", err
	}

	repository := config.NewHosts(daemon.dirs.Config, daemon.dirs.State)

	document, err := repository.Load(ctx, hostName)
	if errors.Is(err, os.ErrNotExist) {
		document, err = config.NewHostDocument(path, candidate.Value)
	}

	if err != nil {
		return "", fmt.Errorf("load or create host VM config document: %w", err)
	}

	document.Node = candidate.Node

	diff, err := repository.Write(ctx, hostName, document, dryRun)
	if err != nil {
		return "", fmt.Errorf("write host VM config candidate: %w", err)
	}

	return diff, nil
}

func (daemon *Daemon) writePresetCandidate(
	ctx context.Context,
	path, name string,
	data []byte,
	dryRun bool,
) (string, error) {
	presetName, err := config.ParsePresetName(name)
	if err != nil {
		return "", fmt.Errorf("parse preset name %q: %w", name, err)
	}

	if slices.Contains(config.BuiltinPresetNames(), presetName) {
		return "", fmt.Errorf("user preset %q conflicts with a built-in preset", name)
	}

	candidate, err := config.ParsePreset(path, data)
	if err != nil {
		return "", fmt.Errorf("parse preset config candidate: %w", err)
	}

	names, err := daemon.configHostNames()
	if err != nil {
		return "", err
	}

	overrides := map[config.PresetName]*config.Document[config.PresetConfig]{presetName: candidate}
	for _, hostName := range names {
		if _, err := daemon.loadEffective(ctx, hostName, nil, nil, overrides); err != nil {
			return "", err
		}
	}

	repository := config.NewPresets(daemon.dirs.Config)

	document, err := repository.Load(ctx, presetName)
	if errors.Is(err, os.ErrNotExist) {
		document, err = config.NewPresetDocument(path, candidate.Value)
	}

	if err != nil {
		return "", fmt.Errorf("load or create preset config document: %w", err)
	}

	document.Node = candidate.Node

	diff, err := repository.Write(ctx, presetName, document, dryRun)
	if err != nil {
		return "", fmt.Errorf("write preset config candidate: %w", err)
	}

	return diff, nil
}
