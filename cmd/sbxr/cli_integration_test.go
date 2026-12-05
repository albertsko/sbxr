package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	localcli "github.com/albertsko/sbxr/internal/local/cli"
	"github.com/albertsko/sbxr/internal/local/config"
	"github.com/albertsko/sbxr/internal/local/jsonrpc"
	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/proto/api"
)

type integrationDaemon struct {
	ctx        context.Context
	dirs       paths.Dirs
	listener   net.Listener
	done       chan struct{}
	mu         sync.Mutex
	hosts      map[string]api.Host
	lastWrite  api.ConfigWriteRequest
	lastEgress integrationEgressCall
	stopCalled bool
}

type integrationEgressCall struct {
	Method api.Method
	Host   string
	Rule   string
	DryRun bool
}

const integrationDeniedName = "blocked.example"

func startIntegrationDaemon(t *testing.T) *integrationDaemon {
	t.Helper()

	root := privateIntegrationRoot(t)

	//nolint:usetesting // t.TempDir's descriptive path exceeds the macOS Unix socket limit.
	runtimeDir, err := os.MkdirTemp(
		"",
		"s2c-*",
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(runtimeDir); err != nil {
			t.Errorf("remove short runtime directory: %v", err)
		}
	})

	dirs := paths.Dirs{
		Config:  filepath.Join(root, "config"),
		State:   filepath.Join(root, "state"),
		Cache:   filepath.Join(root, "cache"),
		Runtime: runtimeDir,
	}
	for _, dir := range []string{dirs.State, dirs.Cache} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	if err := paths.EnsureRuntime(dirs.Runtime); err != nil {
		t.Fatal(err)
	}

	if err := initializeConfig(t.Context(), dirs.Config); err != nil {
		t.Fatal(err)
	}

	socketPath := filepath.Join(dirs.Runtime, "daemon.sock")

	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(t.Context(), "unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}

	daemon := &integrationDaemon{
		ctx:        t.Context(),
		dirs:       dirs,
		listener:   listener,
		done:       make(chan struct{}),
		mu:         sync.Mutex{},
		hosts:      make(map[string]api.Host),
		lastWrite:  api.ConfigWriteRequest{},
		lastEgress: integrationEgressCall{},
		stopCalled: false,
	}
	go daemon.serve()

	t.Cleanup(func() {
		if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Errorf("close integration daemon: %v", err)
		}

		<-daemon.done
	})

	return daemon
}

func privateIntegrationRoot(t *testing.T) string {
	t.Helper()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	//nolint:usetesting // t.TempDir may be below world-writable /tmp.
	root, err := os.MkdirTemp(
		home,
		".sbxr-cli-test-",
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Errorf("remove CLI integration root: %v", err)
		}
	})

	return root
}

func (d *integrationDaemon) serve() {
	defer close(d.done)

	var connections sync.WaitGroup
	defer connections.Wait()

	for {
		connection, err := d.listener.Accept()
		if err != nil {
			return
		}

		connections.Go(func() {
			d.handle(connection)
		})
	}
}

func (d *integrationDaemon) handle(connection net.Conn) {
	defer func() {
		_ = connection.Close()
	}()

	request, err := jsonrpc.NewReader(connection).ReadRequest()
	if err != nil {
		return
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	writer := jsonrpc.NewWriter(connection)

	switch request.Method {
	case api.MethodDaemonStatus:
		hosts := d.allHosts()
		_ = writer.WriteResult(request.ID, api.DaemonStatusResult{
			Version:       "integration",
			PID:           os.Getpid(),
			UptimeSeconds: 42,
			Hosts:         hosts,
		})
	case api.MethodDaemonStop:
		d.stopCalled = true
		_ = writer.WriteResult(request.ID, api.DaemonStopResult{Accepted: true})
	case api.MethodHostCreate:
		d.handleHostCreate(writer, request)
	case api.MethodHostList:
		_ = writer.WriteResult(request.ID, api.HostListResult{Hosts: d.allHosts()})
	case api.MethodHostStatus:
		var params api.HostStatusRequest
		if !d.decode(writer, request, &params) {
			return
		}

		host, ok := d.hosts[params.Name]
		if !ok {
			d.writeRPCError(writer, request.ID, api.ErrorCodeNotFound, "host does not exist")
			return
		}

		_ = writer.WriteResult(request.ID, api.HostStatusResult{Host: host})
	case api.MethodHostStart:
		d.handleHostState(writer, request, api.HostStateRunning)
	case api.MethodHostStop:
		d.handleHostState(writer, request, api.HostStateStopped)
	case api.MethodHostRemove:
		d.handleHostRemove(writer, request)
	case api.MethodHostUse:
		d.handleHostUse(writer, request)
	case api.MethodHostShell:
		var params api.HostShellRequest
		if !d.decode(writer, request, &params) {
			return
		}

		if _, ok := d.hosts[params.Name]; !ok {
			d.writeRPCError(writer, request.ID, api.ErrorCodeNotFound, "host does not exist")
			return
		}

		if err := writer.WriteResult(request.ID, api.HostShellResult{}); err != nil {
			return
		}

		_, _ = connection.Write([]byte("shell-ready\n"))
	case api.MethodHostShellResize:
		d.writeRPCError(writer, request.ID, api.ErrorCodeNotFound, "no live terminal session")
	case api.MethodConfigWrite:
		d.handleConfigWrite(writer, request)
	case api.MethodConfigStatus:
		statuses := make([]api.HostConfigStatus, 0, len(d.hosts))
		for _, host := range d.allHosts() {
			statuses = append(statuses, api.HostConfigStatus{
				Name:   host.Name,
				Status: host.ConfigStatus,
				Error:  host.ConfigError,
			})
		}

		_ = writer.WriteResult(request.ID, api.ConfigStatusResult{Hosts: statuses})
	case api.MethodEgressList:
		d.handleEgressList(writer, request)
	case api.MethodEgressAllow, api.MethodEgressDeny, api.MethodEgressRemove:
		d.handleEgressMutation(writer, request)
	case api.MethodEgressDenied:
		d.handleEgressDenied(connection, writer, request)
	case api.MethodEgressAllowLast:
		d.handleEgressAllowLast(writer, request)
	case api.MethodCredTest:
		_ = writer.WriteResult(request.ID, api.CredTestResult{
			Success: true,
			Source:  "file",
			Header:  "Authorization",
			Shape:   "Bearer {<secret>}",
		})
	case api.MethodCredAdd,
		api.MethodCredList,
		api.MethodCredRemove,
		api.MethodCARotate,
		api.MethodCAExport,
		api.MethodDoctorContainer:
		d.writeRPCError(writer, request.ID, api.ErrorCodeUsage, "method not implemented by integration fixture")
	default:
		d.writeRPCError(writer, request.ID, api.ErrorCodeUsage, "method not found")
	}
}

func (d *integrationDaemon) handleEgressList(writer *jsonrpc.Writer, request jsonrpc.Request) {
	var params api.EgressListRequest
	if !d.decode(writer, request, &params) {
		return
	}

	if _, ok := d.hosts[params.Host]; !ok {
		d.writeRPCError(writer, request.ID, api.ErrorCodeNotFound, "host does not exist")
		return
	}

	d.lastEgress = integrationEgressCall{
		Method: request.Method,
		Host:   params.Host,
		Rule:   "",
		DryRun: false,
	}

	_ = writer.WriteResult(request.ID, api.EgressListResult{
		Host:       params.Host,
		Generation: 7,
		Rules: []api.EgressRule{
			{
				Verdict: "allow",
				Rule:    "registry-1.docker.io",
				Source: api.EgressRuleSource{
					Kind:   "preset",
					File:   "",
					Line:   0,
					Preset: "registries",
				},
			},
			{
				Verdict: "deny",
				Rule:    "example.net",
				Source: api.EgressRuleSource{
					Kind:   "host",
					File:   "hosts/dev.yaml",
					Line:   8,
					Preset: "",
				},
			},
		},
	})
}

func (d *integrationDaemon) handleEgressMutation(writer *jsonrpc.Writer, request jsonrpc.Request) {
	var call integrationEgressCall

	switch request.Method { //nolint:exhaustive // This helper receives only egress mutation methods.
	case api.MethodEgressAllow:
		var params api.EgressAllowRequest
		if !d.decode(writer, request, &params) {
			return
		}

		call = integrationEgressCall{
			Method: request.Method,
			Host:   params.Host,
			Rule:   params.Rule,
			DryRun: params.DryRun,
		}
	case api.MethodEgressDeny:
		var params api.EgressDenyRequest
		if !d.decode(writer, request, &params) {
			return
		}

		call = integrationEgressCall{
			Method: request.Method,
			Host:   params.Host,
			Rule:   params.Rule,
			DryRun: params.DryRun,
		}
	case api.MethodEgressRemove:
		var params api.EgressRemoveRequest
		if !d.decode(writer, request, &params) {
			return
		}

		call = integrationEgressCall{
			Method: request.Method,
			Host:   params.Host,
			Rule:   params.Rule,
			DryRun: params.DryRun,
		}
	default:
		d.writeRPCError(writer, request.ID, api.ErrorCodeAssertionFailure, "invalid egress mutation method")
		return
	}

	if _, ok := d.hosts[call.Host]; !ok {
		d.writeRPCError(writer, request.ID, api.ErrorCodeNotFound, "host does not exist")
		return
	}

	d.lastEgress = call
	diff := "--- hosts/" + call.Host + ".yaml\n+++ hosts/" + call.Host + ".yaml\n+    - " + call.Rule + "\n"

	switch request.Method { //nolint:exhaustive // This helper receives only egress mutation methods.
	case api.MethodEgressAllow:
		_ = writer.WriteResult(request.ID, api.EgressAllowResult{
			Host:    call.Host,
			Rule:    call.Rule,
			Changed: true,
			Diff:    diff,
		})
	case api.MethodEgressDeny:
		_ = writer.WriteResult(request.ID, api.EgressDenyResult{
			Host:    call.Host,
			Rule:    call.Rule,
			Changed: true,
			Diff:    diff,
		})
	case api.MethodEgressRemove:
		_ = writer.WriteResult(request.ID, api.EgressRemoveResult{
			Host:    call.Host,
			Rule:    call.Rule,
			Changed: true,
			Diff:    diff,
		})
	default:
		d.writeRPCError(writer, request.ID, api.ErrorCodeAssertionFailure, "invalid egress mutation result")
	}
}

func (d *integrationDaemon) handleEgressDenied(
	connection net.Conn,
	writer *jsonrpc.Writer,
	request jsonrpc.Request,
) {
	var params api.EgressDeniedRequest
	if !d.decode(writer, request, &params) {
		return
	}

	if _, ok := d.hosts[params.Filter.Host]; !ok {
		d.writeRPCError(writer, request.ID, api.ErrorCodeNotFound, "host does not exist")
		return
	}

	d.lastEgress = integrationEgressCall{
		Method: request.Method,
		Host:   params.Filter.Host,
		Rule:   "",
		DryRun: false,
	}

	initial := integrationDeniedEvent(41, params.Filter.Host, integrationDeniedName)
	if err := writer.WriteResult(request.ID, api.EgressDeniedResult{
		Events: []api.EgressAuditEvent{initial},
		Cursor: initial.ID,
	}); err != nil || !params.Follow {
		return
	}

	followed := integrationDeniedEvent(42, params.Filter.Host, "followed.example")

	payload, err := json.Marshal(followed)
	if err != nil {
		return
	}

	payload = append(payload, '\n')
	_, _ = connection.Write(payload)
}

func integrationDeniedEvent(id uint64, host, name string) api.EgressAuditEvent {
	return api.EgressAuditEvent{
		ID:         id,
		Time:       time.Date(2026, 11, 29, 12, 0, int(id-40), 0, time.UTC),
		Host:       host,
		Kind:       "flow",
		Proto:      testProtocolTCP,
		Dst:        "203.0.113.10:443",
		Name:       name,
		NameSource: "sni",
		Verdict:    "deny",
		Reason:     "default_deny",
		Rule:       "",
		Generation: 7,
		Count:      1,
		Gap:        false,
		Error:      "",
	}
}

func (d *integrationDaemon) handleEgressAllowLast(writer *jsonrpc.Writer, request jsonrpc.Request) {
	var params api.EgressAllowLastRequest
	if !d.decode(writer, request, &params) {
		return
	}

	if _, ok := d.hosts[params.Host]; !ok {
		d.writeRPCError(writer, request.ID, api.ErrorCodeNotFound, "host does not exist")
		return
	}

	d.lastEgress = integrationEgressCall{
		Method: request.Method,
		Host:   params.Host,
		Rule:   integrationDeniedName,
		DryRun: params.DryRun,
	}

	_ = writer.WriteResult(request.ID, api.EgressAllowLastResult{
		Host:    params.Host,
		Rule:    integrationDeniedName,
		Changed: true,
		Diff:    "--- hosts/dev.yaml\n+++ hosts/dev.yaml\n+    - " + integrationDeniedName + "\n",
	})
}

func (d *integrationDaemon) decode(
	writer *jsonrpc.Writer,
	request jsonrpc.Request,
	params any,
) bool {
	if err := request.DecodeParams(params); err != nil {
		d.writeRPCError(writer, request.ID, api.ErrorCodeUsage, err.Error())
		return false
	}

	return true
}

func (d *integrationDaemon) handleHostCreate(writer *jsonrpc.Writer, request jsonrpc.Request) {
	var params api.HostCreateRequest
	if !d.decode(writer, request, &params) {
		return
	}

	if _, exists := d.hosts[params.Name]; exists {
		d.writeRPCError(writer, request.ID, api.ErrorCodeConflict, "host already exists")
		return
	}

	name, err := config.ParseHostName(params.Name)
	if err != nil {
		d.writeRPCError(writer, request.ID, api.ErrorCodeUsage, err.Error())
		return
	}

	document, err := config.NewHostDocument(
		filepath.Join(d.dirs.Config, "hosts", params.Name+".yaml"),
		config.NewHostConfig(),
	)
	if err != nil {
		d.writeRPCError(writer, request.ID, api.ErrorCodeConfigInvalid, err.Error())
		return
	}

	if _, err := config.NewHosts(
		d.dirs.Config,
		d.dirs.State,
		d.dirs.Cache,
		d.dirs.Runtime,
	).Write(d.ctx, name, document, false); err != nil {
		d.writeRPCError(writer, request.ID, api.ErrorCodeConfigInvalid, err.Error())
		return
	}

	stateDir := filepath.Join(d.dirs.State, "hosts", params.Name)
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		d.writeRPCError(writer, request.ID, api.ErrorCodeAssertionFailure, err.Error())
		return
	}

	if err := os.WriteFile(
		filepath.Join(stateDir, "state.json"),
		[]byte(`{"created":true}`+"\n"),
		0o600,
	); err != nil {
		d.writeRPCError(writer, request.ID, api.ErrorCodeAssertionFailure, err.Error())
		return
	}

	host := api.Host{
		Name:         params.Name,
		State:        api.HostStateStopped,
		ConfigStatus: api.ConfigStatusApplied,
		ConfigError:  "",
		Failure:      "",
		PublishedPorts: []api.PublishedPort{{
			Protocol:      testProtocolTCP,
			HostPort:      18080,
			ContainerPort: 80,
			ContainerID:   "integration",
		}},
		Processes: []api.VMProcess{{
			Name:                "vm",
			PID:                 1234,
			ResidentMemoryBytes: 64 * 1024 * 1024,
		}},
	}
	d.hosts[params.Name] = host

	if err := d.setDefaultHost(name); err != nil {
		d.writeRPCError(writer, request.ID, api.ErrorCodeConfigInvalid, err.Error())
		return
	}

	_ = writer.WriteResult(request.ID, api.HostCreateResult{
		Host:          host,
		DockerContext: "sbxr-" + params.Name,
	})
}

func (d *integrationDaemon) handleHostState(
	writer *jsonrpc.Writer,
	request jsonrpc.Request,
	state api.HostState,
) {
	var name string

	switch request.Method { //nolint:exhaustive // This helper receives only Host.Start and Host.Stop.
	case api.MethodHostStart:
		var params api.HostStartRequest
		if !d.decode(writer, request, &params) {
			return
		}

		name = params.Name
	case api.MethodHostStop:
		var params api.HostStopRequest
		if !d.decode(writer, request, &params) {
			return
		}

		name = params.Name
	default:
		d.writeRPCError(writer, request.ID, api.ErrorCodeAssertionFailure, "invalid state method")
		return
	}

	host, ok := d.hosts[name]
	if !ok {
		d.writeRPCError(writer, request.ID, api.ErrorCodeNotFound, "host does not exist")
		return
	}

	host.State = state
	d.hosts[name] = host

	if request.Method == api.MethodHostStart {
		_ = writer.WriteResult(request.ID, api.HostStartResult{Host: host})
		return
	}

	_ = writer.WriteResult(request.ID, api.HostStopResult{Host: host})
}

func (d *integrationDaemon) handleHostRemove(writer *jsonrpc.Writer, request jsonrpc.Request) {
	var params api.HostRemoveRequest
	if !d.decode(writer, request, &params) {
		return
	}

	if _, ok := d.hosts[params.Name]; !ok {
		d.writeRPCError(writer, request.ID, api.ErrorCodeNotFound, "host does not exist")
		return
	}

	delete(d.hosts, params.Name)
	_ = os.Remove(filepath.Join(d.dirs.Config, "hosts", params.Name+".yaml"))
	_ = os.RemoveAll(filepath.Join(d.dirs.State, "hosts", params.Name))

	_ = writer.WriteResult(request.ID, api.HostRemoveResult(params))
}

func (d *integrationDaemon) handleHostUse(writer *jsonrpc.Writer, request jsonrpc.Request) {
	var params api.HostUseRequest
	if !d.decode(writer, request, &params) {
		return
	}

	if _, ok := d.hosts[params.Name]; !ok {
		d.writeRPCError(writer, request.ID, api.ErrorCodeNotFound, "host does not exist")
		return
	}

	name := config.HostName(params.Name)
	if err := d.setDefaultHost(name); err != nil {
		d.writeRPCError(writer, request.ID, api.ErrorCodeConfigInvalid, err.Error())
		return
	}

	_ = writer.WriteResult(request.ID, api.HostUseResult(params))
}

func (d *integrationDaemon) setDefaultHost(name config.HostName) error {
	repository := config.NewGlobal(d.dirs.Config)

	document, err := repository.Load(d.ctx)
	if err != nil {
		return fmt.Errorf("load global config: %w", err)
	}

	if document.Value.DefaultHost != nil && *document.Value.DefaultHost == name {
		return nil
	}

	edited, err := config.EditGlobal(document, config.Edit{
		Path:   "/default_host",
		Value:  name,
		Delete: false,
	})
	if err != nil {
		return fmt.Errorf("edit default host: %w", err)
	}

	if _, err := repository.Write(d.ctx, edited, false); err != nil {
		return fmt.Errorf("write default host: %w", err)
	}

	return nil
}

func (d *integrationDaemon) handleConfigWrite(writer *jsonrpc.Writer, request jsonrpc.Request) {
	var params api.ConfigWriteRequest
	if !d.decode(writer, request, &params) {
		return
	}

	file, err := configFileFor(d.dirs.Config, params.File)
	if err != nil {
		d.writeRPCError(writer, request.ID, api.ErrorCodeUsage, err.Error())
		return
	}

	current, err := os.ReadFile(file.Path)
	if err != nil {
		d.writeRPCError(writer, request.ID, api.ErrorCodeConfigInvalid, err.Error())
		return
	}

	digest := sha256.Sum256(current)
	if hex.EncodeToString(digest[:]) != params.ExpectedSHA256 {
		d.writeRPCError(writer, request.ID, api.ErrorCodeConflict, "config changed since it was read")
		return
	}

	if _, err := canonicalConfigContent(d.dirs, file, []byte(params.Content)); err != nil {
		d.writeRPCError(writer, request.ID, api.ErrorCodeConfigInvalid, err.Error())
		return
	}

	changed := !bytes.Equal(current, []byte(params.Content))

	diff := config.UnifiedDiff(file.Path, current, []byte(params.Content))
	if changed && !params.DryRun {
		tempPath := file.Path + ".integration.tmp"
		if err := os.WriteFile(tempPath, []byte(params.Content), 0o600); err != nil {
			d.writeRPCError(writer, request.ID, api.ErrorCodeAssertionFailure, err.Error())
			return
		}

		if err := os.Rename(tempPath, file.Path); err != nil {
			d.writeRPCError(writer, request.ID, api.ErrorCodeAssertionFailure, err.Error())
			return
		}
	}

	d.lastWrite = params
	_ = writer.WriteResult(request.ID, api.ConfigWriteResult{Changed: changed, Diff: diff})
}

func (d *integrationDaemon) writeRPCError(
	writer *jsonrpc.Writer,
	id jsonrpc.ID,
	code api.ErrorCode,
	message string,
) {
	_ = writer.WriteError(id, &jsonrpc.Error{
		Code:    jsonrpc.ErrorInternal,
		Message: message,
		Data:    jsonrpc.ErrorData{Code: code},
	})
}

func (d *integrationDaemon) allHosts() []api.Host {
	hosts := make([]api.Host, 0, len(d.hosts))
	for _, host := range d.hosts {
		hosts = append(hosts, host)
	}

	return hosts
}

func (d *integrationDaemon) configWrite() api.ConfigWriteRequest {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.lastWrite
}

func (d *integrationDaemon) egressCall() integrationEgressCall {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.lastEgress
}

func (d *integrationDaemon) stopped() bool {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.stopCalled
}

func runIntegrationCLI(
	t *testing.T,
	daemon *integrationDaemon,
	_ string,
	args ...string,
) (string, string, error) {
	t.Helper()

	var output, errorOutput bytes.Buffer

	client := localcli.NewClient(localcli.ClientOptions{
		SocketPath:       filepath.Join(daemon.dirs.Runtime, "daemon.sock"),
		Executable:       "",
		DaemonLogPath:    "",
		StartTimeout:     0,
		DisableAutoStart: true,
	})
	dirs := daemon.dirs
	err := runCommand(t.Context(), args, &commandDeps{
		input:       strings.NewReader(""),
		output:      &output,
		errorOutput: &errorOutput,
		environ: []string{
			testTermDumb,
			"NO_COLOR=1",
			testPlainCobra,
			"DOCKER_CONFIG=" + filepath.Join(filepath.Dir(dirs.Config), "docker"),
		},
		dirs:      &dirs,
		client:    client,
		installer: localcli.UnavailableInstaller{},
	})

	return output.String(), errorOutput.String(), err
}

func TestCLIShowsBracedSecretTemplates(t *testing.T) {
	t.Parallel()

	daemon := startIntegrationDaemon(t)

	hostPath := filepath.Join(daemon.dirs.Config, "hosts", testHostName+".yaml")
	if err := os.MkdirAll(filepath.Dir(hostPath), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(hostPath, []byte(`version: 1
credentials:
  - name: legacy
    domain: api.example.test
    header: Authorization
    template: "Bearer {{secret}}"
    source:
      file:
        path: /Users/example/token
`), 0o600); err != nil {
		t.Fatal(err)
	}

	output, stderr, err := runIntegrationCLI(t, daemon, "", "config", "validate")
	assertCLIResult(
		t,
		output,
		stderr,
		err,
		"warning: "+hostPath+":6:15: credential template uses {{secret}}; write {secret} instead",
	)

	output, stderr, err = runIntegrationCLI(t, daemon, "", "cred", "test", "legacy", "--host", testHostName)
	assertCLIResult(t, output, stderr, err, "Bearer {<secret>}")
}

func TestCLIWithInProcessJSONRPCDaemon(t *testing.T) {
	t.Parallel()

	daemon := startIntegrationDaemon(t)

	output, stderr, err := runIntegrationCLI(t, daemon, "", "host", "create", testHostName, "--json")
	assertCLIResult(t, output, stderr, err, `"docker_context":"sbxr-dev"`)

	output, stderr, err = runIntegrationCLI(t, daemon, "", "host", "list")
	assertCLIResult(t, output, stderr, err, "64.0 MiB")

	output, stderr, err = runIntegrationCLI(t, daemon, "", "host", "status", "--json")
	assertCLIResult(t, output, stderr, err, `"resident_memory_bytes":67108864`)

	for _, action := range []string{"start", "stop"} {
		output, stderr, err = runIntegrationCLI(t, daemon, "", "host", action, "--json")
		assertCLIResult(t, output, stderr, err, `"name":"`+testHostName+`"`)
	}

	output, stderr, err = runIntegrationCLI(t, daemon, "", "host", "use", testHostName, "--json")
	assertCLIResult(t, output, stderr, err, `"name":"`+testHostName+`"`)

	output, stderr, err = runIntegrationCLI(t, daemon, "", "env", "--json")
	assertCLIResult(t, output, stderr, err, `"export":"export DOCKER_CONTEXT=sbxr-dev"`)

	output, stderr, err = runIntegrationCLI(t, daemon, "", "egress", "list")
	assertCLIResult(t, output, stderr, err, "preset:registries")

	output, stderr, err = runIntegrationCLI(
		t,
		daemon,
		"",
		"egress",
		"allow",
		"example.com",
		"--dry-run",
		"--json",
	)
	assertCLIResult(t, output, stderr, err, `"rule":"example.com","changed":true`)
	assertIntegrationEgressCall(t, daemon.egressCall(), integrationEgressCall{
		Method: api.MethodEgressAllow,
		Host:   testHostName,
		Rule:   "example.com",
		DryRun: true,
	})

	output, stderr, err = runIntegrationCLI(
		t,
		daemon,
		"",
		"egress",
		"deny",
		"203.0.113.0/24",
		"--host",
		testHostName,
	)
	assertCLIResult(t, output, stderr, err, "Denied rule")
	assertIntegrationEgressCall(t, daemon.egressCall(), integrationEgressCall{
		Method: api.MethodEgressDeny,
		Host:   testHostName,
		Rule:   "203.0.113.0/24",
		DryRun: false,
	})

	output, stderr, err = runIntegrationCLI(
		t,
		daemon,
		"",
		"egress",
		"remove",
		"203.0.113.0/24",
		"--json",
	)
	assertCLIResult(t, output, stderr, err, `"host":"`+testHostName+`","rule":"203.0.113.0/24"`)

	output, stderr, err = runIntegrationCLI(t, daemon, "", "egress", "allow", "--last", "--dry-run")
	assertCLIResult(t, output, stderr, err, "Would allow rule")
	assertIntegrationEgressCall(t, daemon.egressCall(), integrationEgressCall{
		Method: api.MethodEgressAllowLast,
		Host:   testHostName,
		Rule:   integrationDeniedName,
		DryRun: true,
	})

	output, stderr, err = runIntegrationCLI(t, daemon, "", "egress", "denied", "--json")
	assertCLIResult(t, output, stderr, err, `"name":"`+integrationDeniedName+`"`)

	output, stderr, err = runIntegrationCLI(t, daemon, "", "egress", "denied", "--follow")
	assertCLIResult(t, output, stderr, err, `"name":"followed.example"`)
	assertEgressFollowNDJSON(t, output)

	_, _, err = runIntegrationCLI(t, daemon, "", "egress", "allow", "https://example.com")
	if localcli.Code(err) != api.ErrorCodeUsage {
		t.Fatalf("egress allow invalid rule error = %v, want usage", err)
	}

	_, _, err = runIntegrationCLI(t, daemon, "", "egress", "allow", "example.com", "--last")
	if localcli.Code(err) != api.ErrorCodeUsage {
		t.Fatalf("egress allow rule with --last error = %v, want usage", err)
	}

	output, stderr, err = runIntegrationCLI(t, daemon, "", "daemon", "status", "--json")
	assertCLIResult(t, output, stderr, err, `"version":"integration"`)

	output, stderr, err = runIntegrationCLI(t, daemon, "", "config", "path", "--json")
	assertCLIResult(t, output, stderr, err, `"path":"`+daemon.dirs.Config+`"`)

	output, stderr, err = runIntegrationCLI(t, daemon, "", "config", "validate", "--json")
	assertCLIResult(t, output, stderr, err, `"valid":true`)

	editor := writeIntegrationEditor(t)
	output, stderr, err = runIntegrationCLI(
		t,
		daemon,
		"",
		"config",
		"edit",
		"--editor",
		editor,
		"--json",
	)
	assertCLIResult(t, output, stderr, err, `"changed":true`)

	if daemon.configWrite().ExpectedSHA256 == "" {
		t.Error("config edit sent an empty ExpectedSHA256")
	}

	_, _, err = runIntegrationCLI(t, daemon, "", "config", "fmt", "--check")
	if localcli.Code(err) != api.ErrorCodeConfigInvalid {
		t.Fatalf("config fmt --check error = %v, want config_invalid", err)
	}

	output, stderr, err = runIntegrationCLI(t, daemon, "", "config", "fmt", "--json")
	assertCLIResult(t, output, stderr, err, `"changed":true`)

	output, stderr, err = runIntegrationCLI(t, daemon, "", "config", "fmt", "--check", "--json")
	assertCLIResult(t, output, stderr, err, `"files"`)

	output, stderr, err = runIntegrationCLI(
		t,
		daemon,
		"",
		"config",
		"show",
		"--effective",
		"--json",
	)
	assertCLIResult(t, output, stderr, err, `"memory":{"value":"3GiB"`)

	output, stderr, err = runIntegrationCLI(t, daemon, "", "config", "status", "--json")
	assertCLIResult(t, output, stderr, err, `"status":"applied"`)

	output, stderr, err = runIntegrationCLI(t, daemon, "", "config", "migrate", "--json")
	assertCLIResult(t, output, stderr, err, `"changed":false`)

	output, stderr, err = runIntegrationCLI(t, daemon, "", "host", "shell")
	assertCLIResult(t, output, stderr, err, "shell-ready")

	_, _, err = runIntegrationCLI(t, daemon, "", "host", "remove", testHostName)
	if localcli.Code(err) != api.ErrorCodeUsage {
		t.Fatalf("host remove without --yes error = %v, want usage", err)
	}

	output, stderr, err = runIntegrationCLI(t, daemon, "", "host", "remove", testHostName, "--yes", "--json")
	assertCLIResult(t, output, stderr, err, `"name":"`+testHostName+`"`)

	output, stderr, err = runIntegrationCLI(t, daemon, "", "daemon", "stop", "--yes", "--json")
	assertCLIResult(t, output, stderr, err, `"accepted":true`)

	if !daemon.stopped() {
		t.Error("Daemon.Stop did not update real server state")
	}
}

func assertIntegrationEgressCall(
	t *testing.T,
	got, want integrationEgressCall,
) {
	t.Helper()

	if got != want {
		t.Errorf("egress RPC = %#v, want %#v", got, want)
	}
}

func assertEgressFollowNDJSON(t *testing.T, output string) {
	t.Helper()

	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) != 2 {
		t.Fatalf("egress denied --follow lines = %d, want 2\n%s", len(lines), output)
	}

	events := make([]api.EgressAuditEvent, len(lines))
	for index, line := range lines {
		if err := json.Unmarshal([]byte(line), &events[index], json.RejectUnknownMembers(true)); err != nil {
			t.Fatalf("decode follow line %d: %v", index, err)
		}
	}

	if events[0].ID != 41 || events[1].ID != 42 {
		t.Errorf("follow event IDs = [%d %d], want [41 42]", events[0].ID, events[1].ID)
	}
}

func assertCLIResult(t *testing.T, output, stderr string, err error, contains string) {
	t.Helper()

	if err != nil {
		t.Fatalf("CLI error = %v\nstderr: %s", err, stderr)
	}

	if stderr != "" {
		t.Fatalf("CLI stderr = %q, want empty", stderr)
	}

	if !strings.Contains(output, contains) {
		t.Fatalf("CLI stdout = %q, want it to contain %q", output, contains)
	}
}

func writeIntegrationEditor(t *testing.T) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "edit-config")

	script := `#!/bin/sh
cat > "$1" <<'EOF'
version: 1
default_host: dev
defaults:
 memory: 3GiB
EOF
`
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	return path
}
