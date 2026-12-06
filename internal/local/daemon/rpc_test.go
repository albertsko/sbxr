package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/jsonrpc"
	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/proto/api"
)

const (
	testHostName      = "dev"
	testReloadHost    = "reload"
	testDaemonVersion = "test"
	testFileKind      = "file"
)

func TestJSONRPCHostLifecycleWithoutStart(t *testing.T) {
	t.Parallel()

	service, done := startTestDaemon(t)

	var create api.HostCreateResult
	callRPC(t, service.SocketPath(), 1, api.MethodHostCreate, api.HostCreateRequest{Name: testHostName}, &create)

	if create.Host.Name != testHostName || create.Host.State != api.HostStateStopped {
		t.Fatalf("Host.Create result = %+v", create)
	}

	var list api.HostListResult
	callRPC(t, service.SocketPath(), 2, api.MethodHostList, api.HostListRequest{}, &list)

	if len(list.Hosts) != 1 || list.Hosts[0].Name != testHostName {
		t.Fatalf("Host.List result = %+v", list)
	}

	var status api.DaemonStatusResult
	callRPC(t, service.SocketPath(), 3, api.MethodDaemonStatus, api.DaemonStatusRequest{}, &status)

	if status.PID != os.Getpid() || status.Version != testDaemonVersion || len(status.Hosts) != 1 {
		t.Fatalf("Daemon.Status result = %+v", status)
	}

	var use api.HostUseResult
	callRPC(t, service.SocketPath(), 4, api.MethodHostUse, api.HostUseRequest{Name: testHostName}, &use)

	if use.Name != testHostName {
		t.Fatalf("Host.Use result = %+v", use)
	}

	hostPath := filepath.Join(testDirs(t, service).Config, "hosts", testHostName+".yaml")

	before, err := os.ReadFile(hostPath)
	if err != nil {
		t.Fatal(err)
	}

	digest := sha256.Sum256(before)

	var write api.ConfigWriteResult
	callRPC(t, service.SocketPath(), 5, api.MethodConfigWrite, api.ConfigWriteRequest{
		File:           "hosts/" + testHostName + ".yaml",
		Content:        "version: 1\negress:\n  allow:\n    - 192.0.2.0/24\n",
		ExpectedSHA256: hex.EncodeToString(digest[:]),
		DryRun:         true,
	}, &write)

	if !write.Changed || write.Diff == "" {
		t.Fatalf("Config.Write dry-run result = %+v", write)
	}

	var configStatus api.ConfigStatusResult
	callRPC(t, service.SocketPath(), 6, api.MethodConfigStatus, api.ConfigStatusRequest{}, &configStatus)

	if len(configStatus.Hosts) != 1 || configStatus.Hosts[0].Status != api.ConfigStatusApplied {
		t.Fatalf("Config.Status result = %+v", configStatus)
	}

	var remove api.HostRemoveResult
	callRPC(t, service.SocketPath(), 7, api.MethodHostRemove, api.HostRemoveRequest{Name: testHostName}, &remove)

	if remove.Name != testHostName {
		t.Fatalf("Host.Remove result = %+v", remove)
	}

	var stop api.DaemonStopResult
	callRPC(t, service.SocketPath(), 8, api.MethodDaemonStop, api.DaemonStopRequest{}, &stop)

	if !stop.Accepted {
		t.Fatal("Daemon.Stop was not accepted")
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("daemon did not stop")
	}
}

func TestHostCreatePreservesPreexistingConfig(t *testing.T) {
	t.Parallel()

	service, done := startTestDaemon(t)
	dirs := testDirs(t, service)

	hostDir := filepath.Join(dirs.Config, "hosts")
	if err := os.MkdirAll(hostDir, 0o700); err != nil {
		t.Fatal(err)
	}

	hostPath := filepath.Join(hostDir, testHostName+".yaml")

	content := []byte(`# e2e preseed
version: 1
registry_mirrors:
  - http://192.0.2.10:5000
egress:
  allow:
    - 192.0.2.10
`)
	if err := os.WriteFile(hostPath, content, 0o600); err != nil {
		t.Fatal(err)
	}

	var create api.HostCreateResult
	callRPC(t, service.SocketPath(), 1, api.MethodHostCreate, api.HostCreateRequest{Name: testHostName}, &create)

	if create.Host.Name != testHostName || create.Host.State != api.HostStateStopped {
		t.Fatalf("Host.Create result = %+v", create)
	}

	after, err := os.ReadFile(hostPath)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(after, content) {
		t.Fatalf("preexisting host config changed:\n%s", after)
	}

	var remove api.HostRemoveResult
	callRPC(t, service.SocketPath(), 2, api.MethodHostRemove, api.HostRemoveRequest{Name: testHostName}, &remove)

	stopTestDaemon(t, service, done)
}

func TestDaemonSocketAndSingleInstanceLock(t *testing.T) {
	t.Parallel()

	first, firstDone := startTestDaemon(t)

	// Dialing can succeed before listen finishes setting the socket mode.
	var status api.DaemonStatusResult
	callRPC(t, first.SocketPath(), 1, api.MethodDaemonStatus, api.DaemonStatusRequest{}, &status)

	info, err := os.Stat(first.SocketPath())
	if err != nil {
		t.Fatal(err)
	}

	if info.Mode().Perm() != 0o600 {
		t.Fatalf("daemon socket mode = %04o, want 0600", info.Mode().Perm())
	}

	dirs := testDirs(t, first)

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	second, err := New(Options{
		Dirs:       dirs,
		Executable: executable,
		Version:    testDaemonVersion,
		Logger:     slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}

	err = second.Serve(t.Context())
	if !errors.Is(err, errDaemonRunning) {
		t.Fatalf("second Serve() error = %v, want errDaemonRunning", err)
	}

	first.requestStop()

	select {
	case err := <-firstDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first daemon did not stop")
	}
}

func TestExternalInvalidConfigIsRejected(t *testing.T) {
	t.Parallel()

	service, done := startTestDaemon(t)

	var create api.HostCreateResult
	callRPC(t, service.SocketPath(), 1, api.MethodHostCreate, api.HostCreateRequest{Name: testReloadHost}, &create)

	dirs := testDirs(t, service)

	hostPath := filepath.Join(dirs.Config, "hosts", testReloadHost+".yaml")
	if err := os.WriteFile(hostPath, []byte("version: 1\nunknown: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)

	for {
		var result api.ConfigStatusResult
		callRPC(t, service.SocketPath(), 2, api.MethodConfigStatus, api.ConfigStatusRequest{}, &result)

		if len(result.Hosts) == 1 && result.Hosts[0].Status == api.ConfigStatusRejected {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("Config.Status did not reject invalid external config: %+v", result)
		}

		time.Sleep(20 * time.Millisecond)
	}

	var remove api.HostRemoveResult
	callRPC(t, service.SocketPath(), 3, api.MethodHostRemove, api.HostRemoveRequest{Name: testReloadHost}, &remove)

	if remove.Name != testReloadHost {
		t.Fatalf("Host.Remove result = %+v", remove)
	}

	stopTestDaemon(t, service, done)
}

func TestStoredBracedSecretTemplateWarnsWithoutRejection(t *testing.T) {
	t.Parallel()

	service, done := startTestDaemon(t)

	var create api.HostCreateResult
	callRPC(t, service.SocketPath(), 1, api.MethodHostCreate, api.HostCreateRequest{Name: testReloadHost}, &create)

	dirs := testDirs(t, service)

	secretPath := filepath.Join(dirs.State, "credential")
	if err := os.WriteFile(secretPath, []byte("test-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Configs written from the v0.1.2 docs use {{secret}} and must keep loading.
	hostPath := filepath.Join(dirs.Config, "hosts", testReloadHost+".yaml")
	if err := os.WriteFile(hostPath, []byte(`version: 1
credentials:
  - name: legacy
    domain: api.example.test
    header: Authorization
    template: "Bearer {{secret}}"
    source:
      file:
        path: `+secretPath+`
`), 0o600); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)

	for {
		var result api.ConfigStatusResult
		callRPC(t, service.SocketPath(), 2, api.MethodConfigStatus, api.ConfigStatusRequest{}, &result)

		if len(result.Hosts) == 1 && result.Hosts[0].Status == api.ConfigStatusApplied &&
			len(result.Hosts[0].Warnings) == 1 {
			if !strings.Contains(
				result.Hosts[0].Warnings[0],
				`credential "legacy" template uses {{secret}}; write {secret} instead`,
			) {
				t.Fatalf("Config.Status warning = %q", result.Hosts[0].Warnings[0])
			}

			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("Config.Status did not warn about a stored {{secret}} template: %+v", result)
		}

		time.Sleep(20 * time.Millisecond)
	}

	var tested api.CredTestResult
	callRPC(t, service.SocketPath(), 3, api.MethodCredTest, api.CredTestRequest{
		Host: testReloadHost,
		Name: "legacy",
	}, &tested)

	if tested.Shape != "Bearer {<secret>}" {
		t.Fatalf("Cred.Test shape = %q, want the stray braces visible", tested.Shape)
	}

	var remove api.HostRemoveResult
	callRPC(t, service.SocketPath(), 4, api.MethodHostRemove, api.HostRemoveRequest{Name: testReloadHost}, &remove)

	stopTestDaemon(t, service, done)
}

func TestCredentialAndCARPCsKeepLastGoodConfig(t *testing.T) {
	t.Parallel()

	service, done := startTestDaemon(t)

	var create api.HostCreateResult
	callRPC(t, service.SocketPath(), 1, api.MethodHostCreate, api.HostCreateRequest{Name: testHostName}, &create)

	persisted, err := service.vms.Load(t.Context(), testHostName)
	if err != nil {
		t.Fatal(err)
	}

	if persisted.HostID == "" || persisted.CAProvisionPending || persisted.CAProvisionStore != "" {
		t.Fatalf("created VM state = %+v", persisted)
	}

	paths, err := service.vms.Paths(testHostName)
	if err != nil {
		t.Fatal(err)
	}

	identity, err := state.DataDiskIdentityOf(paths.DataDisk)
	if err != nil || persisted.DataDiskInit == nil || *persisted.DataDiskInit != identity {
		t.Fatalf("created DataDiskInit = %+v, want %+v (%v)", persisted.DataDiskInit, identity, err)
	}

	secretPath := filepath.Join(testDirs(t, service).State, "credential")
	if err := os.WriteFile(secretPath, []byte("test-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ttl := "1m"
	rule := api.CredentialRule{
		Name:     "example",
		Domain:   "api.example.test",
		Header:   "Authorization",
		Template: "Bearer {secret}",
		Source: api.CredentialRef{
			Kind:     testFileKind,
			Keychain: "",
			Service:  "",
			Account:  "",
			Path:     secretPath,
			Argv:     nil,
			Timeout:  "",
		},
		TTL: &ttl,
	}

	var added api.CredAddResult
	callRPC(t, service.SocketPath(), 2, api.MethodCredAdd, api.CredAddRequest{
		Host:   testHostName,
		Rule:   rule,
		DryRun: false,
	}, &added)

	if !added.Changed || added.Rule.Name != rule.Name {
		t.Fatalf("Cred.Add result = %+v", added)
	}

	var listed api.CredListResult
	callRPC(t, service.SocketPath(), 3, api.MethodCredList, api.CredListRequest{Host: testHostName}, &listed)

	if len(listed.Rules) != 1 || listed.Rules[0].Source.Path != secretPath {
		t.Fatalf("Cred.List result = %+v", listed)
	}

	var tested api.CredTestResult
	callRPC(t, service.SocketPath(), 4, api.MethodCredTest, api.CredTestRequest{
		Host: testHostName,
		Name: rule.Name,
	}, &tested)

	if !tested.Success || tested.Source != testFileKind ||
		tested.Header != rule.Header || tested.Shape != "Bearer <secret>" {
		t.Fatalf("Cred.Test result = %+v", tested)
	}

	braced := rule
	braced.Name = "braced"
	braced.Template = "Bearer {{secret}}"

	for index, dryRun := range []bool{true, false} {
		rpcErr := callRPCError(t, service.SocketPath(), jsonrpc.ID(40+index), api.MethodCredAdd, api.CredAddRequest{
			Host:   testHostName,
			Rule:   braced,
			DryRun: dryRun,
		})
		if rpcErr.Code != jsonrpc.ErrorInvalidParams ||
			!strings.Contains(rpcErr.Message, "template uses {{secret}}; write {secret} instead") {
			t.Fatalf("Cred.Add braced template dry_run=%t error = %+v", dryRun, rpcErr)
		}
	}

	actor, ok := service.host(testHostName)
	if !ok {
		t.Fatal("created host actor is unavailable")
	}

	actor.mu.Lock()
	lastGoodManager := actor.credentialManager
	lastGoodGeneration, _, matched := lastGoodManager.Match(rule.Domain)
	actor.mu.Unlock()

	if !matched {
		t.Fatal("last-good credential rule is not active")
	}

	hostPath := filepath.Join(testDirs(t, service).Config, "hosts", testHostName+".yaml")

	lastGoodConfig, err := os.ReadFile(hostPath)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(hostPath, []byte(`version: 1
credentials:
  - name: broken
    domain: api.example.test
    header: Authorization
    template: "Bearer {secret}"
    source:
      command:
        argv: [relative-command]
`), 0o600); err != nil {
		t.Fatal(err)
	}

	waitForConfigStatus(t, service, api.ConfigStatusRejected)

	actor.mu.Lock()
	currentManager := actor.credentialManager
	currentGeneration, _, currentMatched := currentManager.Match(rule.Domain)
	actor.mu.Unlock()

	if currentManager != lastGoodManager ||
		currentGeneration != lastGoodGeneration ||
		!currentMatched {
		t.Fatal("rejected config replaced the last-good credential manager")
	}

	callRPC(t, service.SocketPath(), 5, api.MethodCredTest, api.CredTestRequest{
		Host: testHostName,
		Name: rule.Name,
	}, &tested)

	if !tested.Success {
		t.Fatalf("last-good Cred.Test result = %+v", tested)
	}

	var exported api.CAExportResult
	callRPC(t, service.SocketPath(), 6, api.MethodCAExport, api.CAExportRequest{Host: testHostName}, &exported)

	if exported.Generation == 0 ||
		!bytes.Contains(exported.BundlePEM, []byte("BEGIN CERTIFICATE")) ||
		bytes.Contains(exported.BundlePEM, []byte("PRIVATE KEY")) {
		t.Fatalf("CA.Export result generation = %d, bytes = %d", exported.Generation, len(exported.BundlePEM))
	}

	var rotated api.CARotateResult
	callRPC(t, service.SocketPath(), 7, api.MethodCARotate, api.CARotateRequest{Host: testHostName}, &rotated)

	if rotated.Generation <= exported.Generation || !rotated.Pending {
		t.Fatalf("CA.Rotate result = %+v", rotated)
	}

	if err := os.WriteFile(hostPath, lastGoodConfig, 0o600); err != nil {
		t.Fatal(err)
	}

	waitForConfigStatus(t, service, api.ConfigStatusApplied)

	var removed api.CredRemoveResult
	callRPC(t, service.SocketPath(), 8, api.MethodCredRemove, api.CredRemoveRequest{
		Host:   testHostName,
		Name:   rule.Name,
		DryRun: false,
	}, &removed)

	if !removed.Changed {
		t.Fatalf("Cred.Remove result = %+v", removed)
	}

	var remove api.HostRemoveResult
	callRPC(t, service.SocketPath(), 9, api.MethodHostRemove, api.HostRemoveRequest{Name: testHostName}, &remove)

	stopTestDaemon(t, service, done)
}

func waitForConfigStatus(t *testing.T, service *Daemon, want api.ConfigStatus) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)

	for {
		actor, ok := service.host(testHostName)
		if !ok {
			t.Fatal("host actor is unavailable")
		}

		actor.mu.Lock()
		status := actor.configStatus
		actor.mu.Unlock()

		if status == want {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("config status = %q, want %q", status, want)
		}

		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-t.Context().Done():
			timer.Stop()
			t.Fatal(t.Context().Err())
		case <-timer.C:
		}
	}
}

func startTestDaemon(t *testing.T) (*Daemon, <-chan error) {
	t.Helper()

	return startTestDaemonWithReload(t, 10*time.Millisecond)
}

func startTestDaemonWithReload(t *testing.T, reloadInterval time.Duration) (*Daemon, <-chan error) {
	t.Helper()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	//nolint:usetesting // t.TempDir may be below world-writable /tmp.
	root, err := os.MkdirTemp(
		home,
		".sbxr-daemon-test-",
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Errorf("remove daemon test directory: %v", err)
		}
	})

	dirs := paths.Dirs{
		Config:  filepath.Join(root, "config"),
		State:   filepath.Join(root, "state"),
		Cache:   filepath.Join(root, "cache"),
		Runtime: filepath.Join(root, "run"),
	}

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	service, err := New(Options{
		Dirs:           dirs,
		Executable:     executable,
		Version:        testDaemonVersion,
		Logger:         slog.New(slog.DiscardHandler),
		ReloadInterval: reloadInterval,
		RestartBackoff: 10 * time.Millisecond,
		StopTimeout:    time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	finished := make(chan struct{})

	go func() {
		defer close(finished)

		done <- service.Serve(context.Background())
	}()

	waitForDaemonSocket(t, service.SocketPath(), done)
	t.Cleanup(func() {
		service.requestStop()

		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			t.Error("daemon did not stop during cleanup")
		}
	})

	return service, done
}

func stopTestDaemon(t *testing.T, service *Daemon, done <-chan error) {
	t.Helper()

	service.requestStop()

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("daemon did not stop")
	}
}

func testDirs(t *testing.T, service *Daemon) paths.Dirs {
	t.Helper()
	return service.dirs
}

func waitForDaemonSocket(t *testing.T, socketPath string, done <-chan error) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)

	for {
		conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", socketPath)
		if err == nil {
			_ = conn.Close()
			return
		}

		select {
		case serveErr := <-done:
			t.Fatalf("daemon exited before readiness: %v", serveErr)
		default:
		}

		if time.Now().After(deadline) {
			t.Fatalf("wait for daemon socket: %v", err)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

func callRPC(t *testing.T, socketPath string, id jsonrpc.ID, method api.Method, params, result any) {
	t.Helper()

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	if err := jsonrpc.NewWriter(conn).WriteRequest(id, method, params); err != nil {
		t.Fatal(err)
	}

	if err := jsonrpc.NewReader(conn).ReadResponse(id, result); err != nil {
		t.Fatal(err)
	}
}
