package daemon

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/albertsko/sbxr/internal/host/audit"
	"github.com/albertsko/sbxr/internal/host/ca"
	"github.com/albertsko/sbxr/internal/host/creds"
	"github.com/albertsko/sbxr/internal/host/egress/intercept"
	"github.com/albertsko/sbxr/internal/host/egress/policy"
	"github.com/albertsko/sbxr/internal/host/fdkeeper"
	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/host/layout"
	"github.com/albertsko/sbxr/internal/host/network/flows"
	"github.com/albertsko/sbxr/internal/host/network/link"
	"github.com/albertsko/sbxr/internal/host/network/resolver"
	networkstack "github.com/albertsko/sbxr/internal/host/network/stack"
	"github.com/albertsko/sbxr/internal/host/vmm"
	"github.com/albertsko/sbxr/internal/local/config"
	"github.com/albertsko/sbxr/internal/local/dockerapi"
	"github.com/albertsko/sbxr/internal/local/idle"
	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/logging"
	"github.com/albertsko/sbxr/internal/proto/api"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
	"golang.org/x/sys/unix"
)

const (
	processCheckInterval = 500 * time.Millisecond
	processStartTimeout  = 15 * time.Second
)

type host struct {
	daemon *Daemon
	name   string
	logger *slog.Logger
	paths  state.Paths

	ctx    context.Context
	cancel context.CancelFunc

	trustMu               sync.Mutex
	admission             admission
	control               bootControl
	dockerInputFrames     bool
	readiness             readinessStamp
	power                 hostPower
	idleState             idle.LifecycleState
	idleStopStarted       time.Time
	idleCommitting        bool
	reconcileAfter        time.Time
	unknownSpawn          bool
	resolvingGuest        bool
	guestCancel           context.CancelFunc
	wakes                 idle.WakeGroup
	ready                 atomic.Bool
	adminEpoch            atomic.Uint64
	transition            atomic.Uint64
	mu                    sync.Mutex
	lifecycle             api.HostState
	configStatus          api.ConfigStatus
	configError           string
	failure               string
	vm                    state.VM
	effective             *config.EffectiveHost
	egressPolicy          *policy.Policy
	egressGen             uint64
	certificateAuthority  *ca.Manager
	credentialManager     *creds.Manager
	credentialGeneration  uint64
	credentialFingerprint string
	interceptor           *intercept.Proxy
	nextForwardID         uint64
	forwards              map[uint64]context.CancelFunc
	caLoadReason          string
	network               *networkRuntime
	docker                io.Closer
	closed                bool
}

type networkRuntime struct {
	lease      *fdkeeper.Lease
	endpoint   *link.Endpoint
	stack      *networkstack.Stack
	policy     *policyState
	flows      *flows.Handler
	resolver   *resolver.Resolver
	publisher  Publisher
	hostServer io.Closer
}

func newHost(ctx context.Context, daemon *Daemon, name string) (*host, error) {
	hostCtx, cancel := context.WithCancel(ctx)

	hostPaths, err := daemon.vms.EnsureHost(ctx, name)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("ensure host VM state directory: %w", err)
	}

	runtimeDir := daemon.vmRuntimeDir(name)
	if err := ensureDirectory(runtimeDir); err != nil {
		cancel()
		return nil, err
	}

	dockerDir := daemon.dockerRuntimeDir(name)
	if err := ensureDirectory(dockerDir); err != nil {
		cancel()
		return nil, err
	}

	for _, socketPath := range []string{
		filepath.Join(runtimeDir, "netkeep.sock"),
		filepath.Join(runtimeDir, guestapi.AgentSocketName),
		filepath.Join(runtimeDir, guestapi.HostSocketName),
		filepath.Join(runtimeDir, guestapi.DockerSocketName),
		filepath.Join(dockerDir, guestapi.DockerSocketName),
	} {
		if err := paths.CheckSocketPath(socketPath); err != nil {
			cancel()
			return nil, fmt.Errorf("validate host VM socket path: %w", err)
		}
	}

	actor := &host{
		daemon:            daemon,
		name:              name,
		logger:            logging.ForHost(daemon.logger, name),
		paths:             hostPaths,
		ctx:               hostCtx,
		cancel:            cancel,
		trustMu:           sync.Mutex{},
		admission:         admission{},
		control:           bootControl{},
		readiness:         readinessStamp{},
		dockerInputFrames: false,
		idleState:         idle.LifecycleState{},
		idleStopStarted:   time.Time{},
		idleCommitting:    false,
		reconcileAfter:    time.Time{},
		unknownSpawn:      false,
		resolvingGuest:    false,
		guestCancel:       nil,
		wakes:             idle.WakeGroup{},
		ready:             atomic.Bool{},
		adminEpoch:        atomic.Uint64{},
		transition:        atomic.Uint64{},
		power:             hostPower{},
		mu:                sync.Mutex{},
		lifecycle:         api.HostStateStopped,
		configStatus:      api.ConfigStatusRejected,
		configError:       "effective config has not been validated",
		failure:           "",
		vm: state.VM{
			HostID:                "",
			CAProvisionPending:    false,
			CAProvisionStore:      "",
			Generation:            1,
			CAPublishedGeneration: 0,
			DesiredRunning:        false,
			GuestBootID:           "",
			Processes:             []state.ProcessIdentity{},
		},
		effective:             nil,
		egressPolicy:          policy.Closed(1),
		egressGen:             1,
		certificateAuthority:  nil,
		credentialManager:     nil,
		credentialGeneration:  0,
		credentialFingerprint: "",
		interceptor:           nil,
		nextForwardID:         0,
		forwards:              make(map[uint64]context.CancelFunc),
		caLoadReason:          "",
		network:               nil,
		docker:                nil,
		closed:                false,
	}

	persisted, err := daemon.vms.Load(ctx, name)
	switch {
	case err == nil:
		actor.vm = persisted
		actor.transition.Store(persisted.TransitionID)
		actor.idleState.TransitionID = idle.TransitionID(persisted.TransitionID)
		actor.idleState.WakeIntentPersisted = persisted.DesiredRunning

		if actor.vm.HostID == "" {
			actor.vm.HostID, err = newHostID()
			if err != nil {
				cancel()
				return nil, err
			}

			actor.vm.CAProvisionPending = true
			actor.vm.CAProvisionStore = string(config.CAKeyStoreFile)

			if err := daemon.vms.Write(ctx, name, actor.vm); err != nil {
				cancel()
				return nil, fmt.Errorf("persist durable host VM identity: %w", err)
			}
		}

		if err := actor.loadCA(ctx, actor.vm.CAProvisionPending, true); err != nil {
			cancel()
			return nil, err
		}

		if actor.vm.CAProvisionPending && actor.caLoadReason == "" {
			actor.vm.CAProvisionPending = false
			actor.vm.CAProvisionStore = ""

			if err := daemon.vms.Write(ctx, name, actor.vm); err != nil {
				_ = actor.certificateAuthority.Close()

				cancel()

				return nil, fmt.Errorf("complete legacy CA provisioning transition: %w", err)
			}
		}
	case errors.Is(err, state.ErrNotFound):
	default:
		actor.lifecycle = api.HostStateFailed
		actor.failure = err.Error()
	}

	dockerPath := filepath.Join(dockerDir, guestapi.DockerSocketName)

	docker, err := daemon.hooks.StartDockerEndpoint(hostCtx, DockerEndpointOptions{
		Name:       name,
		SocketPath: dockerPath,
		Reserve:    actor.reserveDocker,
		Logger:     actor.logger,
	})
	if err != nil {
		cancel()
		return nil, fmt.Errorf("start Docker endpoint for host VM %q: %w", name, err)
	}

	actor.docker = docker

	go actor.monitor()
	go actor.observeGuest()

	return actor, nil
}

func (daemon *Daemon) vmRuntimeDir(name string) string {
	return filepath.Join(daemon.dirs.Runtime, "vms", name)
}

func (daemon *Daemon) dockerRuntimeDir(name string) string {
	return filepath.Join(daemon.dirs.Runtime, "hosts", name)
}

func (actor *host) status() api.Host {
	actor.mu.Lock()
	defer actor.mu.Unlock()

	processes := make([]api.VMProcess, 0, len(actor.vm.Processes))
	for _, process := range actor.vm.Processes {
		resident, _ := processResidentMemory(process.PID)
		processes = append(processes, api.VMProcess{
			Name:                string(process.Kind),
			PID:                 process.PID,
			ResidentMemoryBytes: resident,
		})
	}

	slices.SortFunc(processes, func(left, right api.VMProcess) int {
		return stringsCompare(left.Name, right.Name)
	})

	lifecycle := actor.lifecycle
	if actor.idleState.Lifecycle == idle.LifecycleWaking && lifecycle != api.HostStateStopping {
		lifecycle = api.HostStateWaking
	}

	return api.Host{
		Idle:           actor.idleStatusLocked(),
		Name:           actor.name,
		State:          lifecycle,
		ConfigStatus:   actor.configStatus,
		ConfigError:    actor.configError,
		Failure:        actor.failure,
		CA:             actor.caStatusLocked(),
		PublishedPorts: actor.publishedPortsLocked(),
		Processes:      processes,
	}
}

func (actor *host) publishedPortsLocked() []api.PublishedPort {
	if actor.network == nil || actor.network.publisher == nil {
		return []api.PublishedPort{}
	}

	return slices.Clone(actor.network.publisher.Ports())
}

func (actor *host) applyConfig(effective config.EffectiveHost) (resultErr error) {
	actor.trustMu.Lock()
	defer actor.trustMu.Unlock()

	actor.mu.Lock()
	defer actor.mu.Unlock()

	pendingRestart := actor.effective != nil && restartFingerprint(*actor.effective) != restartFingerprint(effective)
	policyChanged := actor.effective == nil || !sameEgress(actor.effective.Egress, effective.Egress)

	nextPolicy := actor.egressPolicy

	nextGeneration := actor.egressGen
	if policyChanged {
		nextGeneration++

		var err error

		nextPolicy, err = compileHostPolicy(effective, nextGeneration, actor.daemon.fixedDeny)
		if err != nil {
			return err
		}
	}

	credentialUpdate, err := actor.prepareCredentialsLocked(effective, policyChanged)
	if err != nil {
		return err
	}
	defer credentialUpdate.discard()

	trustUpdate, err := actor.applyTrustDefaultLocked(actor.ctx, effective)
	if err != nil {
		return err
	}

	defer func() {
		resultErr = errors.Join(resultErr, trustUpdate.discard())
	}()

	oldAllow, oldDeny := effectivePortPolicy(actor.effective)
	oldLinkState := link.StateClosed

	if actor.network != nil {
		oldLinkState = actor.network.endpoint.State()

		if err := actor.network.publisher.SetPolicy(
			effective.Ports.Allow.Value,
			effective.Ports.Deny.Value,
		); err != nil {
			return fmt.Errorf("apply published port policy: %w", err)
		}

		if oldLinkState != link.StateActive {
			if err := actor.network.endpoint.SetState(link.StateActive); err != nil {
				rollbackErr := actor.network.publisher.SetPolicy(oldAllow, oldDeny)

				return errors.Join(
					fmt.Errorf("activate host VM network: %w", err),
					wrapConfigRollbackError("restore published port policy", rollbackErr),
				)
			}
		}
	}

	if credentialUpdate.replace && !credentialUpdate.ownedManager {
		if err := credentialUpdate.manager.Replace(
			credentialUpdate.generation,
			credentialUpdate.rules,
		); err != nil {
			rollbackErr := actor.rollbackRuntimeConfigLocked(oldAllow, oldDeny, oldLinkState)

			return errors.Join(
				fmt.Errorf("replace credential rules: %w", err),
				rollbackErr,
			)
		}
	}

	revokedNames := credentialDomains(actor.effective)
	revokedNames = append(revokedNames, credentialDomains(&effective)...)

	if credentialUpdate.replaceProxy {
		actor.revokeInterceptionLocked()
		actor.interceptor = credentialUpdate.proxy
		credentialUpdate.proxy = nil
	}

	if credentialUpdate.ownedManager {
		actor.credentialManager = credentialUpdate.manager
		credentialUpdate.manager = nil
		credentialUpdate.ownedManager = false
	}

	if credentialUpdate.replace {
		actor.credentialGeneration = credentialUpdate.generation
		actor.credentialFingerprint = credentialUpdate.fingerprint
	}

	actor.commitConfigLocked(
		effective,
		nextPolicy,
		nextGeneration,
		policyChanged,
		credentialUpdate.replace,
		revokedNames,
		pendingRestart,
	)
	trustUpdate.commit()

	return nil
}

func (actor *host) commitConfigLocked(
	effective config.EffectiveHost,
	nextPolicy *policy.Policy,
	nextGeneration uint64,
	policyChanged bool,
	credentialsChanged bool,
	revokedNames []string,
	pendingRestart bool,
) {
	if actor.effective == nil || !reflect.DeepEqual(*actor.effective, effective) {
		effectiveCopy := effective

		actor.effective = &effectiveCopy
		if timeout, err := time.ParseDuration(string(effective.IdleTimeout.Value)); err == nil {
			input := newIdleEvent(idle.EventTimeoutChanged)
			input.Timeout, input.ConfigRevision = timeout, actor.idleState.ConfigRevision+1
			actor.idleEventLocked(input)
		}
	}

	actor.egressPolicy = nextPolicy
	actor.egressGen = nextGeneration

	if actor.network != nil {
		if policyChanged {
			actor.network.SetPolicy(nextPolicy)
		}

		if credentialsChanged {
			actor.network.flows.RevokeNames(revokedNames)
		}
	}

	actor.configError = ""
	if pendingRestart && actor.lifecycle == api.HostStateRunning {
		actor.configStatus = api.ConfigStatusPendingRestart
	} else {
		actor.configStatus = api.ConfigStatusApplied
	}
}

func effectivePortPolicy(effective *config.EffectiveHost) ([]config.PortRange, []config.PortRange) {
	if effective == nil {
		return []config.PortRange{}, nil
	}

	return effective.Ports.Allow.Value, effective.Ports.Deny.Value
}

func (actor *host) rollbackRuntimeConfigLocked(
	allow []config.PortRange,
	deny []config.PortRange,
	linkState link.State,
) error {
	if actor.network == nil {
		return nil
	}

	return errors.Join(
		wrapConfigRollbackError(
			"restore host VM network state",
			actor.network.endpoint.SetState(linkState),
		),
		wrapConfigRollbackError(
			"restore published port policy",
			actor.network.publisher.SetPolicy(allow, deny),
		),
	)
}

func wrapConfigRollbackError(operation string, err error) error {
	if err == nil {
		return nil
	}

	return fmt.Errorf("%s after rejected config: %w", operation, err)
}

func (actor *host) rejectConfig(err error) {
	actor.mu.Lock()
	defer actor.mu.Unlock()

	actor.configStatus = api.ConfigStatusRejected
	actor.configError = err.Error()

	if actor.effective == nil && actor.network != nil {
		actor.egressGen++
		actor.egressPolicy = policy.Closed(actor.egressGen)
		actor.network.SetPolicy(actor.egressPolicy)
	}
}

func sameEgress(left, right config.EffectiveEgress) bool {
	return slices.Equal(left.Allow, right.Allow) && slices.Equal(left.Deny, right.Deny)
}

func restartFingerprint(effective config.EffectiveHost) string {
	return fmt.Sprintf(
		"%d|%s|%s|%v|%v|%s",
		effective.CPUs.Value,
		effective.Memory.Value,
		effective.Disk.Value,
		effective.Shares.Value,
		effective.RegistryMirrors.Value,
		effective.CAKeyStore.Value,
	)
}

func (actor *host) spawnForWakeLocked(ctx context.Context, id idle.TransitionID) error {
	if actor.fenceProtocolLocked() {
		return errors.New(actor.failure)
	}

	if actor.unknownSpawn {
		return errors.New("interrupted VM spawn requires process reconciliation")
	}

	if actor.closed {
		return errors.New("host VM supervisor is closed")
	}

	if actor.lifecycle == api.HostStateRunning || actor.lifecycle == api.HostStateStarting {
		actor.idleEventLocked(transitionEvent(idle.EventWakeIntentPersisted, id, true))
		return nil
	}

	if len(actor.vm.Processes) != 0 {
		return errors.New("previous VM runtime requires reconciliation")
	}

	if actor.effective == nil {
		return fmt.Errorf("host VM config is not valid: %s", actor.configError)
	}

	image, err := actor.launchImageLocked(ctx)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return err
		}

		return actor.failStartLocked(err)
	}

	actor.vm.DesiredRunning = true
	actor.vm.Intent = state.IntentWake

	actor.vm.TransitionID = uint64(id)
	if actor.vm.Generation == math.MaxUint64 {
		return errors.New("host VM generation exhausted")
	}

	actor.vm.Generation++

	if err := actor.daemon.vms.Write(ctx, actor.name, actor.vm); err != nil {
		actor.idleEventLocked(transitionEvent(idle.EventWakeIntentPersisted, id, false))
		return fmt.Errorf("persist desired running state: %w", err)
	}

	actor.idleEventLocked(transitionEvent(idle.EventWakeIntentPersisted, id, true))

	return actor.startImageLocked(ctx, image)
}

func (actor *host) startLocked(ctx context.Context) error {
	if actor.fenceProtocolLocked() {
		return errors.New(actor.failure)
	}

	if len(actor.vm.Processes) != 0 {
		return errors.New("previous VM runtime requires reconciliation")
	}

	image, err := actor.launchImageLocked(ctx)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return err
		}

		return actor.failStartLocked(err)
	}

	return actor.startImageLocked(ctx, image)
}

func (actor *host) startImageLocked(ctx context.Context, image layout.Paths) error {
	actor.control = bootControl{}
	actor.vm.ControlToken = [32]byte{}
	actor.vm.GuestBootID = ""
	actor.lifecycle = api.HostStateStarting
	actor.failure = ""

	if err := actor.startCA(ctx); err != nil {
		actor.logger.WarnContext(
			ctx,
			"host VM CA is degraded; credential interception is disabled",
			logging.Err(err),
		)
	}

	if err := validateImage(image); err != nil {
		return actor.failStartLocked(err)
	}

	if err := actor.cleanRuntimeSockets(); err != nil {
		return actor.failStartLocked(err)
	}

	keeperFile, vmFile, err := socketPair()
	if err != nil {
		return actor.failStartLocked(err)
	}

	keeper, err := actor.spawnNetkeep(keeperFile)
	if err != nil {
		_ = keeperFile.Close()
		_ = vmFile.Close()

		return actor.failStartLocked(err)
	}

	_ = keeperFile.Close()

	startCtx, cancel := context.WithTimeout(ctx, processStartTimeout)
	defer cancel()

	keeperSocket := actor.keeperSocket()
	if err := waitForSocket(startCtx, keeperSocket); err != nil {
		_ = vmFile.Close()
		_ = terminatePID(keeper.PID)

		return actor.failStartLocked(err)
	}

	lease, err := fdkeeper.Acquire(startCtx, keeperSocket)
	if err != nil {
		_ = vmFile.Close()
		_ = terminatePID(keeper.PID)

		return actor.failStartLocked(fmt.Errorf("acquire network descriptor: %w", err))
	}

	network, err := actor.startNetwork(actor.ctx, lease)
	if err != nil {
		_ = vmFile.Close()
		_ = lease.Close()
		_ = terminatePID(keeper.PID)

		return actor.failStartLocked(err)
	}

	vmProcess, err := actor.spawnVM(vmFile, image)

	_ = vmFile.Close()
	if err != nil {
		_ = network.Close()
		_ = terminatePID(keeper.PID)

		return actor.failStartLocked(err)
	}

	actor.network = network
	actor.daemon.registerNetwork(network)

	actor.vm.Processes = []state.ProcessIdentity{keeper, vmProcess}

	actor.vm.AgentProtocol = guestapi.ProtocolVersion
	if err := actor.daemon.vms.Write(ctx, actor.name, actor.vm); err != nil {
		_ = actor.closeNetworkLocked()
		_ = actor.terminateProcessesLocked(ctx)

		return actor.failStartLocked(err)
	}

	if actor.vm.Intent == state.IntentWake {
		testBoundary(actor.paths.Dir, "wake_spawned")
	}

	if err := actor.network.endpoint.SetState(link.StateActive); err != nil {
		_ = actor.closeNetworkLocked()
		_ = actor.terminateProcessesLocked(ctx)

		return actor.failStartLocked(fmt.Errorf("activate host VM network: %w", err))
	}

	actor.lifecycle = api.HostStateRunning
	actor.daemon.dns.setRunning(actor, true)

	if actor.configStatus != api.ConfigStatusPendingRestart {
		actor.configStatus = api.ConfigStatusApplied
	}

	go actor.captureGuestBootID(actor.vm.Generation)

	return nil
}

func (actor *host) failStartLocked(err error) error {
	actor.lifecycle = api.HostStateFailed
	actor.failure = err.Error()
	actor.logger.ErrorContext(actor.ctx, "host VM start failed", logging.Err(err))

	return err
}

func (actor *host) launchImageLocked(ctx context.Context) (layout.Paths, error) {
	image := actor.daemon.image
	if actor.daemon.guest == nil {
		return image, nil
	}

	if actor.resolvingGuest || actor.closed || len(actor.vm.Processes) != 0 {
		return layout.Paths{}, context.Canceled
	}

	generation, intent, transition := actor.vm.Generation, actor.vm.Intent, actor.vm.TransitionID
	desired := actor.vm.DesiredRunning
	authority := actor.adminEpoch.Load()
	acquireCtx, cancel := context.WithCancel(ctx)
	stopShutdown := context.AfterFunc(actor.ctx, cancel)
	actor.guestCancel = cancel
	actor.resolvingGuest = true
	actor.mu.Unlock()
	payload, err := actor.daemon.guest(acquireCtx)
	actor.mu.Lock()

	if err == nil {
		err = acquireCtx.Err()
	}

	stopShutdown()
	cancel()

	actor.guestCancel = nil

	actor.resolvingGuest = false
	if actor.closed || actor.adminEpoch.Load() != authority || actor.vm.DesiredRunning != desired ||
		actor.vm.Generation != generation ||
		actor.vm.Intent != intent || actor.vm.TransitionID != transition ||
		len(actor.vm.Processes) != 0 {
		return layout.Paths{}, context.Canceled
	}

	if err != nil {
		return layout.Paths{}, fmt.Errorf("acquire launch guest: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return layout.Paths{}, fmt.Errorf("resolve launch guest: %w", err)
	}

	image.Kernel, image.RootImage = payload.Kernel, payload.Root

	return image, nil
}

func validateImage(image layout.Paths) error {
	for name, path := range map[string]string{
		"libkrun directory": image.LibDir,
		"kernel":            image.Kernel,
		"initramfs":         image.Initramfs,
		"root image":        image.RootImage,
	} {
		if path == "" || !filepath.IsAbs(path) {
			return fmt.Errorf("%s path is not configured: %q", name, path)
		}
	}

	return nil
}

func (actor *host) cleanRuntimeSockets() error {
	for _, path := range []string{
		actor.keeperSocket(),
		actor.agentSocket(),
		actor.hostSocket(),
		actor.guestDockerSocket(),
	} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove stale host VM socket %s: %w", path, err)
		}
	}

	return nil
}

func socketPair() (*os.File, *os.File, error) {
	descriptors, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("create host VM network socket pair: %w", err)
	}

	return os.NewFile(uintptr(descriptors[0]), "sbxr-netkeep"),
		os.NewFile(uintptr(descriptors[1]), "sbxr-vm-network"),
		nil
}

func (actor *host) spawnNetkeep(networkFile *os.File) (state.ProcessIdentity, error) {
	//nolint:noctx,gosec // The trusted child must survive daemon cancellation.
	command := exec.Command(
		actor.daemon.executable,
		"__netkeep",
		actor.keeperSocket(),
		"3",
	)
	command.ExtraFiles = []*os.File{networkFile}
	command.SysProcAttr = childProcessAttributes()
	command.Stdout = io.Discard
	command.Stderr = io.Discard

	if err := command.Start(); err != nil {
		return state.ProcessIdentity{}, fmt.Errorf("start network custodian: %w", err)
	}

	identity, err := state.CaptureProcess(command.Process.Pid, state.ProcessNetkeep, actor.vm.Generation)
	if err != nil {
		_ = command.Process.Kill()
		_ = command.Wait()

		return state.ProcessIdentity{}, fmt.Errorf("capture network custodian identity: %w", err)
	}

	actor.reap(command, state.ProcessNetkeep)

	return identity, nil
}

func (actor *host) spawnVM(networkFile *os.File, image layout.Paths) (state.ProcessIdentity, error) {
	cfg, err := actor.vmmConfig(image)
	if err != nil {
		return state.ProcessIdentity{}, err
	}

	data, err := json.Marshal(cfg)
	if err != nil {
		return state.ProcessIdentity{}, fmt.Errorf("encode VMM config: %w", err)
	}

	configPath := filepath.Join(actor.daemon.vmRuntimeDir(actor.name), "vm-config.json")
	if err := writePrivateFile(configPath, data); err != nil {
		return state.ProcessIdentity{}, err
	}

	//nolint:noctx,gosec // The trusted child must survive daemon cancellation.
	command := exec.Command(
		actor.daemon.executable,
		"__vm",
		configPath,
	)
	command.ExtraFiles = []*os.File{networkFile}
	command.SysProcAttr = childProcessAttributes()
	command.Stdout = io.Discard
	command.Stderr = io.Discard

	if err := command.Start(); err != nil {
		return state.ProcessIdentity{}, fmt.Errorf("start libkrun VM: %w", err)
	}

	testSpawn(actor.paths.Dir, command.Process.Pid)

	identity, err := state.CaptureProcess(command.Process.Pid, state.ProcessVM, actor.vm.Generation)
	if err != nil {
		_ = command.Process.Kill()
		_ = command.Wait()

		return state.ProcessIdentity{}, fmt.Errorf("capture libkrun VM identity: %w", err)
	}

	actor.reap(command, state.ProcessVM)

	return identity, nil
}

func (actor *host) reap(command *exec.Cmd, kind state.ProcessKind) {
	go func() {
		err := command.Wait()
		if err != nil {
			actor.logger.WarnContext(
				actor.ctx,
				"host VM child exited",
				slog.String(logging.KeyComponent, string(kind)),
				logging.Err(err),
			)
		}
	}()
}

func (actor *host) vmmConfig(image layout.Paths) (vmm.Config, error) {
	if actor.effective == nil {
		return vmm.Config{}, errors.New("effective config is unavailable")
	}

	memoryBytes, err := parseByteSize(actor.effective.Memory.Value)
	if err != nil {
		return vmm.Config{}, err
	}

	memoryMiB := memoryBytes >> 20
	if memoryMiB == 0 || memoryMiB > math.MaxUint32 {
		return vmm.Config{}, fmt.Errorf("host VM memory %s does not fit VMM MiB range", actor.effective.Memory.Value)
	}

	cmdline, err := guestKernelCmdline(
		actor.effective.RegistryMirrors.Value,
		dataFormatAllowed(actor.vm.DataDiskInit, actor.paths.DataDisk),
	)
	if err != nil {
		return vmm.Config{}, err
	}

	return vmm.Config{
		LibDir:    image.LibDir,
		Kernel:    image.Kernel,
		Initramfs: image.Initramfs,
		Cmdline:   cmdline,
		CPUs:      uint8(actor.effective.CPUs.Value),
		MemoryMiB: uint32(memoryMiB),
		Disks: []vmm.Disk{
			{ID: vmm.RootBlockID, Path: image.RootImage, ReadOnly: true},
			{ID: vmm.DataBlockID, Path: actor.paths.DataDisk, ReadOnly: false},
		},
		NetFD: 3,
		MAC:   guestapi.GuestMAC,
		VsockPorts: []vmm.VsockPort{
			{Port: guestapi.AgentPort, Path: actor.agentSocket(), Listen: true},
			{Port: guestapi.HostPort, Path: actor.hostSocket(), Listen: false},
			{Port: guestapi.DockerPort, Path: actor.guestDockerSocket(), Listen: true},
		},
		ConsolePath: actor.paths.Console,
	}, nil
}

func dataFormatAllowed(marker *state.DataDiskIdentity, dataDisk string) bool {
	if marker == nil {
		return false
	}

	identity, err := state.DataDiskIdentityOf(dataDisk)

	return err == nil && identity == *marker
}

func guestKernelCmdline(registryMirrors []string, allowDataFormat bool) (string, error) {
	data, err := json.Marshal(registryMirrors)
	if err != nil {
		return "", fmt.Errorf("encode guest registry mirrors: %w", err)
	}

	arguments := make([]string, 0, 2)
	if len(registryMirrors) != 0 {
		arguments = append(
			arguments,
			guestapi.RegistryMirrorsKernelArgument+"="+base64.RawURLEncoding.EncodeToString(data),
		)
	}

	if allowDataFormat {
		arguments = append(arguments, "sbxr.data_init=blank")
	}

	return strings.Join(arguments, " "), nil
}

func parseByteSize(value config.ByteSize) (uint64, error) {
	text := string(value)
	units := map[string]uint64{
		"KiB": 1 << 10,
		"MiB": 1 << 20,
		"GiB": 1 << 30,
		"TiB": 1 << 40,
	}

	for suffix, multiplier := range units {
		if !strings.HasSuffix(text, suffix) {
			continue
		}

		number, err := strconv.ParseUint(strings.TrimSuffix(text, suffix), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("parse byte size %q: %w", value, err)
		}

		if number > math.MaxUint64/multiplier {
			return 0, fmt.Errorf("byte size %q overflows uint64", value)
		}

		return number * multiplier, nil
	}

	return 0, fmt.Errorf("byte size %q has an unsupported unit", value)
}

func writePrivateFile(path string, data []byte) error {
	temp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-")
	if err != nil {
		return fmt.Errorf("create private temporary file: %w", err)
	}

	tempPath := temp.Name()
	defer func() { _ = os.Remove(tempPath) }()

	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return fmt.Errorf("set private file mode: %w", err)
	}

	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("write private file: %w", err)
	}

	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return fmt.Errorf("sync private file: %w", err)
	}

	if err := temp.Close(); err != nil {
		return fmt.Errorf("close private file: %w", err)
	}

	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("replace private file: %w", err)
	}

	return nil
}

func (actor *host) startNetwork(ctx context.Context, lease *fdkeeper.Lease) (*networkRuntime, error) {
	endpoint, err := link.New(link.Options{LinkAddress: link.GatewayMAC, QueueDepth: 0})
	if err != nil {
		return nil, fmt.Errorf("create host VM network endpoint: %w", err)
	}

	if err := endpoint.AttachDescriptor(lease.File()); err != nil {
		endpoint.Close()

		return nil, fmt.Errorf("attach host VM network descriptor: %w", err)
	}

	policyState := newPolicyState(actor.egressPolicy)

	hostResolver, err := resolver.NewWithSelector(resolver.Options{
		Host:       actor.name,
		DecideName: policyState.DecideName,
		DecideAddr: policyState.DecideAddr,
		Upstreams:  nil,
		OnRefused: func(name string, qtype uint16, reason, rule string) {
			actor.auditDNS(policyState, name, qtype, reason, rule)
		},
		Clock:  nil,
		Logger: actor.logger,
	}, actor.daemon.dns.selectUpstreams)
	if err != nil {
		endpoint.Close()

		return nil, fmt.Errorf("create host VM resolver: %w", err)
	}

	flowHandler, err := flows.New(flows.Options{
		Host:                  actor.name,
		Dialer:                &numericDialer{endpoint: endpoint, dialer: net.Dialer{}},
		Policy:                actor.egressPolicy,
		Bound:                 hostResolver.Bound,
		NamesFor:              hostResolver.NamesFor,
		OnDecision:            actor.auditFlow,
		CredentialMatch:       actor.credentialMatch,
		Intercept:             actor.serveIntercepted,
		ClassificationTimeout: 0,
		DialTimeout:           0,
		UDPIdleTimeout:        0,
	})
	if err != nil {
		endpoint.Close()

		return nil, fmt.Errorf("create host VM egress flow handler: %w", err)
	}

	runtimeTracker := actor.admission.tracker()
	acquire := func(kind string) func() { return actor.admission.acquireRuntime(runtimeTracker, kind) }

	hostStack, err := networkstack.New(ctx, networkstack.Options{
		AcquireActivity: acquire,
		Link:            endpoint,
		Dialer:          nil,
		FlowHandler:     flowHandler,
		Resolver:        hostResolver,
		TCPMaxInFlight:  0,
		DialTimeout:     0,
		ResolverTimeout: 0,
		UDPIdleTimeout:  0,
	})
	if err != nil {
		endpoint.Close()

		return nil, fmt.Errorf("create host VM network stack: %w", err)
	}

	publisher, err := actor.daemon.hooks.StartPublisher(ctx, PublisherOptions{
		AcquireActivity: acquire,
		Name:            actor.name,
		Stack:           hostStack,
		Logger:          actor.logger,
	})
	if err != nil {
		hostStack.Close()
		return nil, fmt.Errorf("start port publisher: %w", err)
	}

	var (
		allow = []config.PortRange{}
		deny  []config.PortRange
	)

	if actor.effective != nil {
		allow = actor.effective.Ports.Allow.Value
		deny = actor.effective.Ports.Deny.Value
	}

	if err := publisher.SetPolicy(allow, deny); err != nil {
		_ = publisher.Close()
		hostStack.Close()

		return nil, fmt.Errorf("apply published port policy: %w", err)
	}

	hostServer, err := actor.daemon.hooks.StartHostServer(ctx, HostServerOptions{
		Name:          actor.name,
		SocketPath:    actor.hostSocket(),
		Stack:         hostStack,
		Publisher:     publisher,
		TrustSnapshot: actor.trustSnapshot,
		Logger:        actor.logger,
	})
	if err != nil {
		_ = publisher.Close()
		hostStack.Close()

		return nil, fmt.Errorf("start guest host server: %w", err)
	}

	return &networkRuntime{
		lease:      lease,
		endpoint:   endpoint,
		stack:      hostStack,
		policy:     policyState,
		flows:      flowHandler,
		resolver:   hostResolver,
		publisher:  publisher,
		hostServer: hostServer,
	}, nil
}

func (runtime *networkRuntime) Close() error {
	runtime.SetPolicy(policy.Closed(0))
	_ = runtime.endpoint.SetState(link.StateClosed)
	err := closeAll(runtime.hostServer, runtime.publisher)
	runtime.stack.Close()
	leaseErr := runtime.lease.Close()

	// AttachDescriptor consumes Lease.File, so Lease.Close can report os.ErrClosed.
	if errors.Is(leaseErr, os.ErrClosed) {
		leaseErr = nil
	}

	return errors.Join(err, leaseErr)
}

func (runtime *networkRuntime) SetPolicy(next *policy.Policy) {
	runtime.flows.UpdatePolicy(next)
	runtime.policy.Set(next)
	runtime.resolver.Flush()
}

// Fence the verified worker before interpreting intent or attempting any guest RPC.
func (actor *host) fenceProtocolLocked() bool {
	if !actor.vm.RestartRequired {
		if actor.vm.AgentProtocol == guestapi.ProtocolVersion {
			return false
		}

		worker, ok := actor.process(state.ProcessVM)
		if !ok || confirmedExit(worker) {
			return false
		}
	}

	actor.lifecycle = api.HostStateFailed
	actor.failure = "restart required: live guest agent protocol differs or is unknown; stop and start this host"
	actor.ready.Store(false)
	actor.admission.retire()

	if !actor.vm.RestartRequired || actor.vm.DesiredRunning || actor.vm.Intent != "" {
		next := actor.vm
		next.RestartRequired = true
		next.DesiredRunning = false

		next.Intent = ""
		if err := actor.daemon.vms.Write(actor.ctx, actor.name, next); err != nil {
			actor.vm.RestartRequired = true
			actor.vm.DesiredRunning = true // Retry persistence while the in-memory fence blocks recovery.
			actor.failure += ": persist restart fence: " + err.Error()

			return true
		}

		actor.vm = next
	}

	return true
}

func (actor *host) adopt(ctx context.Context) error {
	actor.mu.Lock()
	defer actor.mu.Unlock()

	if actor.fenceProtocolLocked() {
		return nil
	}

	if actor.vm.Intent == state.IntentIdleStop {
		actor.lifecycle = api.HostStateStopping
		actor.completeIdleExitLocked(ctx)

		return nil
	}

	if actor.vm.Intent == state.IntentWake && len(actor.vm.Processes) != 2 {
		// Without a child launch handshake the daemon may have died between
		// exec and identity persistence. Never unlink a possibly live socket.
		actor.unknownSpawn = true
		actor.lifecycle = api.HostStateFailed
		actor.failure = "interrupted VM spawn requires process reconciliation"

		return nil
	}

	if len(actor.vm.Processes) == 0 {
		if actor.vm.DesiredRunning {
			return actor.startLocked(ctx)
		}

		return nil
	}

	for _, process := range actor.vm.Processes {
		if err := state.VerifyProcess(process); err != nil {
			actor.lifecycle = api.HostStateFailed
			actor.failure = err.Error()

			return fmt.Errorf("verify persisted %s process: %w", process.Kind, err)
		}
	}

	if !actor.vm.DesiredRunning {
		return actor.terminateProcessesLocked(ctx)
	}

	return actor.adoptNetworkLocked(ctx)
}

func (actor *host) adoptNetworkLocked(ctx context.Context) error {
	lease, err := fdkeeper.Acquire(ctx, actor.keeperSocket())
	if err != nil {
		actor.lifecycle = api.HostStateFailed
		actor.failure = err.Error()

		return fmt.Errorf("authenticate to network custodian: %w", err)
	}

	network, err := actor.startNetwork(actor.ctx, lease)
	if err != nil {
		_ = lease.Close()
		actor.lifecycle = api.HostStateFailed
		actor.failure = err.Error()

		return err
	}

	actor.network = network
	actor.daemon.registerNetwork(network)

	network.resolver.Flush()

	if err := network.endpoint.SetState(link.StateActive); err != nil {
		_ = actor.closeNetworkLocked()
		return fmt.Errorf("activate adopted host VM network: %w", err)
	}

	actor.lifecycle = api.HostStateRunning
	actor.daemon.dns.setRunning(actor, true)
	actor.failure = ""
	actor.logger.InfoContext(ctx, "adopted running host VM")

	go actor.captureGuestBootID(actor.vm.Generation)

	return nil
}

func (actor *host) captureGuestBootID(generation uint64) {
	ctx, cancel := context.WithTimeout(actor.ctx, 120*time.Second)
	defer cancel()

	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	client := guestclient.New(actor.agentSocket())
	for {
		info, err := client.Info(ctx)
		if err == nil && info.BootID != "" && info.DockerReady {
			if err := actor.establishReadiness(ctx, generation, client, info.BootID); err == nil {
				return
			}
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (actor *host) stop(ctx context.Context) error {
	actor.mu.Lock()
	defer actor.mu.Unlock()

	actor.adminEpoch.Add(1)
	actor.ready.Store(false)

	if actor.guestCancel != nil {
		actor.guestCancel()
	}

	if actor.closed {
		return nil
	}

	if actor.unknownSpawn {
		return errors.New("interrupted VM spawn requires process reconciliation")
	}

	actor.lifecycle = api.HostStateStopping
	actor.control = bootControl{}

	actor.vm.DesiredRunning = false
	actor.vm.Intent = ""
	actor.runtimeOffLocked()

	if err := actor.daemon.vms.Write(ctx, actor.name, actor.vm); err != nil {
		return fmt.Errorf("persist desired stopped state: %w", err)
	}

	actor.admission.retire()
	networkErr := actor.closeNetworkLocked()

	processErr := actor.terminateProcessesLocked(ctx)
	if len(actor.vm.Processes) != 0 { // Termination clears identities only after confirming every exit.
		actor.lifecycle = api.HostStateFailed
		actor.failure = processErr.Error()
		actor.fenceProtocolLocked()

		return errors.Join(networkErr, processErr)
	}

	actor.lifecycle = api.HostStateStopped
	actor.failure = ""
	actor.vm.RestartRequired = false
	actor.vm.Processes = []state.ProcessIdentity{}
	actor.vm.GuestBootID = ""
	actor.vm.ControlToken = [32]byte{}

	writeErr := actor.daemon.vms.Write(ctx, actor.name, actor.vm)

	return errors.Join(networkErr, processErr, writeErr)
}

func (actor *host) terminateProcessesLocked(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("terminate worker processes: %w", err)
	}

	var errs []error

	if vmProcess, ok := actor.process(state.ProcessVM); ok && !confirmedExit(vmProcess) {
		if actor.vm.AgentProtocol == guestapi.ProtocolVersion {
			client := guestclient.New(actor.agentSocket())

			shutdownCtx, cancel := context.WithTimeout(ctx, min(10*time.Second, actor.daemon.stopTimeout/2))
			if err := client.Shutdown(shutdownCtx); err != nil {
				errs = append(errs, fmt.Errorf("request guest shutdown: %w", err))
			}

			cancel()
		} else if err := signalVerified(vmProcess, syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
			errs = append(errs, err)
		}

		if err := waitProcessExit(ctx, vmProcess, 5*time.Second); err != nil {
			if ctx.Err() != nil {
				return errors.Join(append(errs, err)...)
			}

			if err := terminateWorker(ctx, vmProcess); err != nil {
				errs = append(errs, err)
			}
		}
	}

	if keeper, ok := actor.process(state.ProcessNetkeep); ok && !confirmedExit(keeper) {
		if err := terminateWorker(ctx, keeper); err != nil {
			errs = append(errs, err)
		}
	}

	for _, process := range actor.vm.Processes {
		if err := waitProcessExit(ctx, process, 2*time.Second); err != nil {
			return errors.Join(append(errs, err)...)
		}
	}

	actor.vm.Processes = []state.ProcessIdentity{}

	return errors.Join(errs...)
}

func terminateWorker(ctx context.Context, identity state.ProcessIdentity) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("terminate worker: %w", err)
	}

	if err := signalVerified(identity, syscall.SIGTERM); err != nil {
		return err
	}

	if err := waitProcessExit(ctx, identity, 2*time.Second); err == nil {
		return nil
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("terminate worker: %w", err)
	}

	return signalVerified(identity, syscall.SIGKILL)
}

func (actor *host) process(kind state.ProcessKind) (state.ProcessIdentity, bool) {
	for _, process := range actor.vm.Processes {
		if process.Kind == kind {
			return process, true
		}
	}

	return state.ProcessIdentity{}, false
}

func signalVerified(identity state.ProcessIdentity, signal syscall.Signal) error {
	if err := state.VerifyProcess(identity); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}

		return fmt.Errorf("verify %s process %d before signaling: %w", identity.Kind, identity.PID, err)
	}

	process, err := os.FindProcess(identity.PID)
	if err != nil {
		return fmt.Errorf("find %s process %d: %w", identity.Kind, identity.PID, err)
	}

	if err := process.Signal(signal); err != nil && !errors.Is(err, os.ErrProcessDone) &&
		!errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("signal %s process %d: %w", identity.Kind, identity.PID, err)
	}

	return nil
}

func terminatePID(pid int) error {
	process, err := os.FindProcess(pid)
	if err != nil {
		return fmt.Errorf("find process %d for forced termination: %w", pid, err)
	}

	if err := process.Signal(syscall.SIGKILL); err != nil {
		return fmt.Errorf("force process %d to terminate: %w", pid, err)
	}

	return nil
}

func waitProcessExit(ctx context.Context, identity state.ProcessIdentity, limit time.Duration) error {
	timer := time.NewTimer(limit)
	defer timer.Stop()

	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	for {
		if confirmedExit(identity) {
			return nil
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for %s process %d: %w", identity.Kind, identity.PID, ctx.Err())
		case <-timer.C:
			return fmt.Errorf("%s process %d did not exit within %s", identity.Kind, identity.PID, limit)
		case <-ticker.C:
		}
	}
}

func (actor *host) closeNetworkLocked() error {
	actor.clearPowerLocked()

	if actor.network == nil {
		return nil
	}

	network := actor.network
	actor.network = nil
	actor.daemon.unregisterNetwork(network)

	return network.Close()
}

func (actor *host) monitor() {
	ticker := time.NewTicker(processCheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-actor.ctx.Done():
			return
		case <-ticker.C:
			actor.checkProcesses()
		}
	}
}

func (actor *host) checkProcesses() {
	actor.mu.Lock()
	if actor.fenceProtocolLocked() {
		actor.mu.Unlock()
		return
	}

	if !actor.closed && actor.vm.Intent == state.IntentIdleStop {
		if actor.idleCommitting {
			actor.mu.Unlock()
			return
		}

		complete := actor.completeIdleExitLocked(actor.ctx)
		if !complete && !actor.idleCommitting && !time.Now().Before(actor.reconcileAfter) {
			binding := bootControl{BootID: actor.vm.GuestBootID, Token: actor.vm.ControlToken}
			id := actor.vm.TransitionID
			actor.reconcileAfter = time.Now().Add(3 * time.Second)
			actor.mu.Unlock()
			actor.reconcileLiveIdleStop(actor.ctx, binding, id)

			return
		}
		actor.mu.Unlock()

		return
	}

	if actor.closed || actor.resolvingGuest || actor.unknownSpawn ||
		actor.lifecycle == api.HostStateStopping || !actor.vm.DesiredRunning {
		actor.mu.Unlock()
		return
	}

	generation := actor.vm.Generation
	processes := slices.Clone(actor.vm.Processes)
	lifecycle := actor.lifecycle
	actor.mu.Unlock()

	failed := lifecycle == api.HostStateFailed || len(processes) != 2
	if !failed {
		for _, process := range processes {
			if err := state.VerifyProcess(process); err != nil {
				failed = true
				break
			}
		}
	}

	if !failed {
		return
	}

	timer := time.NewTimer(actor.daemon.restartBackoff)
	defer timer.Stop()

	select {
	case <-actor.ctx.Done():
		return
	case <-timer.C:
	}

	actor.mu.Lock()
	defer actor.mu.Unlock()

	if actor.closed || actor.resolvingGuest || !actor.vm.DesiredRunning ||
		actor.vm.Generation != generation || actor.fenceProtocolLocked() {
		return
	}

	actor.lifecycle = api.HostStateStarting
	actor.admission.retire()
	actor.ready.Store(false)
	actor.runtimeOffLocked()

	_ = actor.closeNetworkLocked()
	if err := actor.terminateProcessesLocked(actor.ctx); err != nil {
		_ = actor.failStartLocked(err)
		return
	}

	actor.vm.Generation++
	actor.vm.Processes = []state.ProcessIdentity{}

	if err := actor.daemon.vms.Write(actor.ctx, actor.name, actor.vm); err != nil {
		_ = actor.failStartLocked(err)
		return
	}

	if err := actor.startLocked(actor.ctx); err != nil {
		return
	}
}

func (actor *host) reserveDocker() (dockerapi.Dial, func()) {
	authority := actor.adminEpoch.Load()

	tracker, release := actor.admission.reserveDemand("docker_connections")
	if release == nil {
		return nil, nil
	}

	return func(ctx context.Context) (net.Conn, error) { return actor.dialDocker(ctx, authority, tracker) }, release
}

func (actor *host) dialDocker(ctx context.Context, authority uint64, tracker *idle.Tracker) (net.Conn, error) {
	if actor.admission.tracker() != tracker {
		return nil, errWakeFailed
	}

	if err := actor.wake(ctx, audit.Demand, authority); err != nil {
		return nil, err
	}

	actor.mu.Lock()
	stamp := actor.readiness
	valid := actor.adminEpoch.Load() == authority && actor.admission.tracker() == tracker &&
		actor.readyForReleaseLocked(stamp)
	actor.mu.Unlock()

	if !valid {
		return nil, errWakeFailed
	}

	conn, err := dialGuestDocker(ctx, actor.guestDockerSocket())
	if err != nil {
		return nil, err
	}

	// A stop or continuity event may have invalidated the shared wake result during the dial.
	actor.mu.Lock()
	valid = actor.adminEpoch.Load() == authority && actor.admission.tracker() == tracker &&
		actor.readyForReleaseLocked(stamp)
	framed := actor.dockerInputFrames
	actor.mu.Unlock()

	if !valid || ctx.Err() != nil {
		_ = conn.Close()
		return nil, errWakeFailed
	}

	if framed {
		return dockerapi.GuestStream(conn), nil
	}

	return conn, nil
}

// The libkrun Unix acceptor has a backlog of five. A shared wake releases up to 128 clients at once.
// Retry only connect failures, before any stream exists or any request bytes have been forwarded.
func dialGuestDocker(ctx context.Context, path string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()

	var dialer net.Dialer

	for {
		conn, err := dialer.DialContext(ctx, "unix", path)
		if err == nil {
			return conn, nil
		}

		if !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.ECONNREFUSED) {
			return nil, fmt.Errorf("dial ready guest Docker endpoint: %w", err)
		}

		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("wait for guest Docker socket capacity: %w", ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (actor *host) close() error {
	actor.mu.Lock()
	actor.clearPowerLocked()

	if actor.closed {
		actor.mu.Unlock()
		return nil
	}

	actor.closed = true
	actor.cancel()
	network := actor.network
	actor.network = nil
	docker := actor.docker
	actor.docker = nil
	actor.revokeInterceptionLocked()
	credentialManager := actor.credentialManager
	actor.credentialManager = nil
	certificateAuthority := actor.certificateAuthority
	actor.certificateAuthority = nil
	actor.mu.Unlock()

	var networkErr error

	if network != nil {
		actor.daemon.unregisterNetwork(network)
		networkErr = network.Close()
	}

	var caErr error
	if certificateAuthority != nil {
		caErr = certificateAuthority.Close()
	}

	var credentialErr error
	if credentialManager != nil {
		credentialErr = credentialManager.Close()
	}

	return errors.Join(networkErr, closeAll(docker), caErr, credentialErr)
}

func (actor *host) detach() {
	actor.mu.Lock()
	actor.clearPowerLocked()

	if actor.closed {
		actor.mu.Unlock()
		return
	}

	actor.closed = true
	actor.cancel()
	network := actor.network
	actor.network = nil
	docker := actor.docker
	actor.docker = nil
	actor.revokeInterceptionLocked()
	credentialManager := actor.credentialManager
	actor.credentialManager = nil
	certificateAuthority := actor.certificateAuthority
	actor.certificateAuthority = nil
	actor.mu.Unlock()

	if network != nil {
		actor.daemon.unregisterNetwork(network)
		_ = network.Close()
	}

	_ = closeAll(docker)

	if certificateAuthority != nil {
		_ = certificateAuthority.Close()
	}

	if credentialManager != nil {
		_ = credentialManager.Close()
	}
}

func (actor *host) keeperSocket() string {
	return filepath.Join(actor.daemon.vmRuntimeDir(actor.name), "netkeep.sock")
}

func (actor *host) agentSocket() string {
	return filepath.Join(actor.daemon.vmRuntimeDir(actor.name), guestapi.AgentSocketName)
}

func (actor *host) hostSocket() string {
	return filepath.Join(actor.daemon.vmRuntimeDir(actor.name), guestapi.HostSocketName)
}

func (actor *host) guestDockerSocket() string {
	return filepath.Join(actor.daemon.vmRuntimeDir(actor.name), guestapi.DockerSocketName)
}

func waitForSocket(ctx context.Context, path string) error {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()

	for {
		info, err := os.Lstat(path)
		if err == nil && info.Mode()&os.ModeSocket != 0 {
			return nil
		}

		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect socket %s: %w", path, err)
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for socket %s: %w", path, ctx.Err())
		case <-ticker.C:
		}
	}
}
