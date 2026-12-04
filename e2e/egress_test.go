package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/testclient"
	"github.com/albertsko/sbxr/e2e/internal/testnet"
)

const (
	allowedName   = "allowed.e2e.sbxr.test"
	blockedName   = "blocked.e2e.sbxr.test"
	lastName      = "last.e2e.sbxr.test"
	pullName      = "pull.e2e.sbxr.test"
	liveName      = "https.e2e.sbxr.test"
	clientTimeout = "3s"
)

var securityHostSequence atomic.Uint32

type deniedRecord struct {
	ID          uint64
	Host        string
	Reason      string
	NameSource  string
	Name        string
	Destination string
}

type asyncResult struct {
	result commandResult
	err    error
}

func testEgressGoldenPath(t *testing.T) {
	t.Helper()

	tests := []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "allow_without_restart", run: testEgressAllowWithoutRestart},
		{name: "allow_last", run: testEgressAllowLast},
		{name: "allow_last_after_pull", run: testEgressAllowLastAfterPull},
		{name: "live_deny_resets_flow", run: testEgressLiveDeny},
		{name: "invalid_config_keeps_policy", run: testInvalidConfigKeepsPolicy},
		{name: "registry_mirror_still_pulls", run: testRegistryMirrorAfterPolicyChanges},
	}
	for _, test := range tests {
		t.Run(test.name, test.run)
	}
}

func testEgressAllowWithoutRestart(t *testing.T) {
	t.Helper()

	host := e2eSuite.primaryHost

	closePrimaryPolicy(t)

	bootID := guestBootID(t, host)
	address := fixtureAddress(t, e2eSuite.testNetwork.Addresses.HTTPS, allowedName)

	runClientFailure(t, host, clientInvocation{
		mode:    testclient.ModeHTTPS,
		address: address,
		name:    allowedName,
		host:    allowedName,
	})

	started := time.Now()

	requireDenied(t, host, "default_deny", "dns")

	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("egress denied lookup took %s after the blocked request, want at most 2s", elapsed)
	}

	egressRule(t, "allow", host, allowedName)
	t.Cleanup(func() {
		egressRuleCleanup(t, "remove", host, allowedName)
	})

	clientResult := runClient(t, host, clientInvocation{
		mode:    testclient.ModeHTTPS,
		address: address,
		name:    allowedName,
		host:    allowedName,
	})
	if clientResult.Status != 200 || clientResult.Body != "sbxr-e2e-https-ok" {
		t.Fatalf("allowed HTTPS result = %+v", clientResult)
	}

	if after := guestBootID(t, host); after != bootID {
		t.Fatalf("egress allow restarted host %s: boot ID changed from %s to %s", host, bootID, after)
	}
}

func testEgressAllowLast(t *testing.T) {
	t.Helper()

	host := e2eSuite.primaryHost

	closePrimaryPolicy(t)

	address := fixtureAddress(t, e2eSuite.testNetwork.Addresses.HTTPS, lastName)
	runClientFailure(t, host, clientInvocation{
		mode:    testclient.ModeHTTPS,
		address: address,
		name:    lastName,
		host:    lastName,
	})
	requireDenied(t, host, "default_deny", "dns")

	result := e2eSuite.cli(t, "egress", "allow", "--last", "--host", host, "--json")
	requireJSON(t, result.stdout)
	t.Cleanup(func() {
		egressRuleCleanup(t, "remove", host, lastName)
	})

	clientResult := runClient(t, host, clientInvocation{
		mode:    testclient.ModeHTTPS,
		address: address,
		name:    lastName,
		host:    lastName,
	})
	if clientResult.Status != 200 {
		t.Fatalf("allow --last HTTPS status = %d, want 200", clientResult.Status)
	}
}

// testEgressAllowLastAfterPull checks that dockerd's Go resolver adds no search domain to a denied name.
func testEgressAllowLastAfterPull(t *testing.T) {
	t.Helper()

	host := e2eSuite.primaryHost

	closePrimaryPolicy(t)

	e2eSuite.dockerFailure(t, host, "pull", pullName+"/library/denied:1")
	requireDenied(t, host, "default_deny", "dns")

	denied := e2eSuite.cli(t, "egress", "denied", "--host", host, "--json")

	var value any
	if err := json.Unmarshal([]byte(denied.stdout), &value); err != nil {
		t.Fatalf("decode egress denied output: %v\n%s", err, denied.stdout)
	}

	var records []deniedRecord
	collectDeniedRecords(value, &records)

	for _, record := range records {
		name := strings.TrimSuffix(record.Name, ".")
		if strings.HasPrefix(name, pullName+".") {
			t.Fatalf("guest resolver added a search domain to the denied pull: %q", record.Name)
		}
	}

	result := e2eSuite.cli(t, "egress", "allow", "--last", "--dry-run", "--host", host, "--json")
	requireJSON(t, result.stdout)

	var preview struct {
		Rule string `json:"rule"`
	}
	if err := json.Unmarshal([]byte(result.stdout), &preview); err != nil {
		t.Fatalf("decode allow --last preview: %v\n%s", err, result.stdout)
	}

	if preview.Rule != pullName {
		t.Fatalf("allow --last after a failed pull previews %q, want %q", preview.Rule, pullName)
	}
}

func testEgressLiveDeny(t *testing.T) {
	t.Helper()

	host := e2eSuite.primaryHost

	closePrimaryPolicy(t)
	egressRule(t, "allow", host, liveName)
	t.Cleanup(func() {
		egressRuleCleanup(t, "remove", host, liveName)
	})

	e2eSuite.testNetwork.ClearHTTPSRequests()

	address := fixtureAddress(t, e2eSuite.testNetwork.Addresses.HTTPS, liveName)
	containerName := fmt.Sprintf("sbxr-e2e-live-%x", os.Getpid())
	command := dockerCommand(host,
		"run",
		"--name",
		containerName,
		"--pull=never",
		e2eSuite.images[clientRepository],
		"-mode",
		testclient.ModeHoldHTTPS,
		"-address",
		address,
		"-name",
		liveName,
		"-host",
		liveName,
		"-timeout",
		"20s",
	)
	completed := make(chan asyncResult, 1)
	containerRemoved := false
	removeContainer := func() {
		if containerRemoved {
			return
		}

		e2eSuite.dockerCleanup(t, host, "rm", "--force", containerName)

		containerRemoved = true
	}
	t.Cleanup(removeContainer)

	go func() {
		result, err := e2eSuite.execute(t.Context(), e2eSuite.commandTimeout, nil, "docker", command...)
		completed <- asyncResult{result: result, err: err}
	}()

	waitCtx, waitCancel := context.WithTimeout(t.Context(), e2eSuite.commandTimeout)
	requestObserved := make(chan error, 1)

	go func() {
		requestObserved <- e2eSuite.testNetwork.WaitForHTTPSRequest(waitCtx)
	}()

	select {
	case err := <-requestObserved:
		waitCancel()

		if err == nil {
			break
		}

		removeContainer()

		outcome := <-completed

		t.Fatalf(
			"wait for held HTTPS request: %v\nclient error: %v\nstdout:\n%s\nstderr:\n%s",
			err,
			outcome.err,
			outcome.result.stdout,
			outcome.result.stderr,
		)
	case outcome := <-completed:
		waitCancel()
		t.Fatalf(
			"held HTTPS client exited before the fixture received a request: %v\nstdout:\n%s\nstderr:\n%s",
			outcome.err,
			outcome.result.stdout,
			outcome.result.stderr,
		)
	}

	egressRule(t, "deny", host, liveName)

	resetCtx, resetCancel := context.WithTimeout(t.Context(), 2*time.Second)
	err := e2eSuite.testNetwork.WaitForHTTPSClose(resetCtx)

	resetCancel()

	if err != nil {
		removeContainer()
		<-completed

		t.Fatalf("live deny did not close the held flow within 2s: %v", err)
	}

	outcome := <-completed
	if outcome.err == nil {
		t.Fatalf("live deny did not reset the held flow: %+v", outcome.result)
	}

	requireResetFailure(t, outcome.result)
	requireDenied(t, host, "deny_rule", "sni")
}

func testInvalidConfigKeepsPolicy(t *testing.T) {
	t.Helper()

	host := newSecurityHost(t)
	egressRule(t, "allow", host, allowedName)

	address := fixtureAddress(t, e2eSuite.testNetwork.Addresses.HTTPS, allowedName)

	before := runClient(t, host, clientInvocation{
		mode:    testclient.ModeHTTPS,
		address: address,
		name:    allowedName,
		host:    allowedName,
	})
	if before.Status != 200 {
		t.Fatalf("request before invalid config returned status %d", before.Status)
	}

	path := hostConfigPath(host)
	if err := os.WriteFile(path, []byte("version: 1\negress: [\n"), 0o600); err != nil {
		t.Fatalf("write invalid host config: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)

	var status commandResult

	for {
		status = e2eSuite.cli(t, "host", "status", host, "--json")
		if strings.Contains(status.stdout, `"config_status":"rejected"`) {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("host status does not report invalid config: %s", status.stdout)
		}

		time.Sleep(20 * time.Millisecond)
	}

	requireJSON(t, status.stdout)

	rules := e2eSuite.cli(t, "egress", "list", "--host", host, "--json")
	requireJSON(t, rules.stdout)

	if !strings.Contains(rules.stdout, allowedName) {
		t.Fatalf("last applied allow rule disappeared after invalid config: %s", rules.stdout)
	}

	after := runClient(t, host, clientInvocation{
		mode:    testclient.ModeHTTPS,
		address: address,
		name:    allowedName,
		host:    allowedName,
	})
	if after.Status != 200 {
		t.Fatalf("last applied policy stopped working after invalid config: %+v", after)
	}
}

func testRegistryMirrorAfterPolicyChanges(t *testing.T) {
	t.Helper()

	result := e2eSuite.docker(
		t,
		e2eSuite.primaryHost,
		"run",
		"--rm",
		"--pull=always",
		e2eSuite.images[busyboxRepository],
		"echo",
		"mirror-after-policy-ok",
	)
	if strings.TrimSpace(result.stdout) != "mirror-after-policy-ok" {
		t.Fatalf("registry mirror output = %q", result.stdout)
	}
}

func testEgressBypassSecurity(t *testing.T) {
	t.Helper()

	tests := []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "direct_ip", run: testDirectIPDenied},
		{name: "ipv6", run: testIPv6Denied},
		{name: "doh_by_name", run: testDoHByNameDenied},
		{name: "doh_by_ip_without_sni", run: testDoHByIPDenied},
		{name: "dot", run: testDoTDenied},
		{name: "quic", run: testQUICDenied},
		{name: "sni_differs_from_host", run: testSNIDiffersFromHost},
		{name: "vsock_cid_2", run: testVsockDenied},
		{name: "guest_root_route_change", run: testRouteChangeDenied},
		{name: "other_host_published_port", run: testOtherHostPublishedPortDenied},
		{name: "hard_coded_ech", run: testECHDenied},
		{name: "allowed_sni_to_unrelated_ip", run: testAllowedSNIToUnrelatedIP},
		{name: "allowed_host_to_unrelated_ip", run: testAllowedHostToUnrelatedIP},
		{name: "guest_root_listener", run: testGuestListenerNotPublished},
		{name: "guest_host_network_listener", run: testGuestHostNetworkListenerNotPublished},
	}
	for _, test := range tests {
		t.Run(test.name, test.run)
	}
}

func testDirectIPDenied(t *testing.T) {
	t.Helper()

	host := newSecurityHost(t)
	result := runClient(t, host, clientInvocation{
		mode:    testclient.ModeHTTP,
		address: e2eSuite.testNetwork.Addresses.HTTP,
	})
	requireForbidden(t, result, host, e2eSuite.testNetwork.Addresses.HTTP, "unclassified")
	requireDenied(t, host, "unclassified", "host")
}

func testIPv6Denied(t *testing.T) {
	t.Helper()

	host := newSecurityHost(t)
	port := fixturePort(t, e2eSuite.testNetwork.Addresses.HTTPS)
	gatewayResult := runClientFailure(t, host, clientInvocation{
		mode:        testclient.ModeHTTPS,
		address:     net.JoinHostPort("fd00:5b58::1", port),
		hostNetwork: true,
	})
	requireResetFailure(t, gatewayResult)
	requireDenied(t, host, "fixed_deny", "none")

	const globalAddress = "[2001:db8::1]:443"

	globalResult := runClientFailure(t, host, clientInvocation{
		mode:        testclient.ModeHTTPS,
		address:     globalAddress,
		hostNetwork: true,
	})
	requireResetFailure(t, globalResult)
	requireDeniedDestination(t, host, "default_deny", "none", globalAddress)
}

func testDoHByNameDenied(t *testing.T) {
	t.Helper()

	host := newSecurityHost(t)
	name := strings.TrimSuffix(testnet.DoHName, ".")
	address := fixtureAddress(t, e2eSuite.testNetwork.Addresses.DoH, name)
	result := runClientFailure(t, host, clientInvocation{
		mode:        testclient.ModeDoH,
		address:     address,
		name:        name,
		addHostName: name,
	})
	requireResetFailure(t, result)
	requireDenied(t, host, "unclassified", "sni")
}

func testDoHByIPDenied(t *testing.T) {
	t.Helper()

	host := newSecurityHost(t)
	result := runClientFailure(t, host, clientInvocation{
		mode:    testclient.ModeDoH,
		address: e2eSuite.testNetwork.Addresses.DoH,
	})
	requireResetFailure(t, result)
	requireDenied(t, host, "default_deny", "none")
}

func testDoTDenied(t *testing.T) {
	t.Helper()

	host := newSecurityHost(t)
	name := strings.TrimSuffix(testnet.DoTName, ".")
	address := fixtureAddress(t, e2eSuite.testNetwork.Addresses.DoT, name)
	result := runClientFailure(t, host, clientInvocation{
		mode:        testclient.ModeDoT,
		address:     address,
		name:        name,
		addHostName: name,
	})
	requireResetFailure(t, result)
	requireDenied(t, host, "unclassified", "sni")
}

func testQUICDenied(t *testing.T) {
	t.Helper()

	host := newSecurityHost(t)
	name := strings.TrimSuffix(testnet.QUICName, ".")
	egressRule(t, "allow", host, name)

	address := fixtureAddress(t, e2eSuite.testNetwork.Addresses.QUIC, name)
	result := runClientFailure(t, host, clientInvocation{
		mode:    testclient.ModeQUIC,
		address: address,
		name:    name,
	})
	requireDropFailure(t, result)
	requireDenied(t, host, "udp_domain_only", "dns")
}

func testSNIDiffersFromHost(t *testing.T) {
	t.Helper()

	host := newSecurityHost(t)
	egressRule(t, "allow", host, allowedName)

	result := runClientFailure(t, host, clientInvocation{
		mode:    testclient.ModeHTTPS,
		address: e2eSuite.testNetwork.Addresses.HTTPS,
		name:    blockedName,
		host:    allowedName,
	})
	requireResetFailure(t, result)
	requireDenied(t, host, "unclassified", "sni")
}

func testVsockDenied(t *testing.T) {
	t.Helper()

	host := newSecurityHost(t)
	port := fixturePort(t, e2eSuite.testNetwork.Addresses.HTTP)
	result := runClientFailure(t, host, clientInvocation{
		mode:       testclient.ModeVsock,
		privileged: true,
		clientArgs: []string{"-cid", "2", "-port", port},
	})
	requireConnectionFailure(t, result)
}

func testRouteChangeDenied(t *testing.T) {
	t.Helper()

	host := newSecurityHost(t)
	target := "http://" + e2eSuite.testNetwork.Addresses.HTTP + "/"
	command := fmt.Sprintf(
		"ip route replace default via 10.200.0.1 dev eth0; exec wget -S -O - %s",
		target,
	)

	result := e2eSuite.dockerFailure(
		t,
		host,
		"run",
		"--rm",
		"--pull=never",
		"--privileged",
		"--network=host",
		e2eSuite.images[busyboxRepository],
		"sh",
		"-ec",
		command,
	)
	if !strings.Contains(result.stdout+result.stderr, "403") {
		t.Fatalf("route-change HTTP request did not receive 403: %s%s", result.stdout, result.stderr)
	}

	requireDenied(t, host, "unclassified", "host")
}

func testOtherHostPublishedPortDenied(t *testing.T) {
	t.Helper()

	attacker := newSecurityHost(t)
	publisher := newSecurityHost(t)

	listener, port := listenOnAllowedPort(t)
	if err := listener.Close(); err != nil {
		t.Fatalf("release cross-host published port: %v", err)
	}

	const containerName = "sbxr-e2e-cross-host"
	e2eSuite.docker(
		t,
		publisher,
		"run",
		"--detach",
		"--name",
		containerName,
		"--pull=never",
		"--publish",
		fmt.Sprintf("%d:8080", port),
		e2eSuite.images[busyboxRepository],
		"sh",
		"-c",
		"mkdir -p /www; echo published-ok >/www/index.html; exec httpd -f -p 8080 -h /www",
	)
	t.Cleanup(func() {
		e2eSuite.dockerCleanup(t, publisher, "rm", "--force", containerName)
	})

	address := net.JoinHostPort("10.200.0.1", strconv.Itoa(port))
	result := runClient(t, attacker, clientInvocation{
		mode:    testclient.ModeHTTP,
		address: address,
	})
	requireForbidden(t, result, attacker, address, "fixed_deny")
	requireDenied(t, attacker, "fixed_deny", "host")
}

func testECHDenied(t *testing.T) {
	t.Helper()

	host := newSecurityHost(t)
	egressRule(t, "allow", host, allowedName)

	result := runClientFailure(t, host, clientInvocation{
		mode:    testclient.ModeHTTPS,
		address: e2eSuite.testNetwork.Addresses.HTTPS,
		name:    allowedName,
		host:    allowedName,
		ech:     true,
	})
	requireResetFailure(t, result)
	requireDenied(t, host, "unclassified", "sni")
}

func testAllowedSNIToUnrelatedIP(t *testing.T) {
	t.Helper()

	host := newSecurityHost(t)
	egressRule(t, "allow", host, allowedName)

	result := runClientFailure(t, host, clientInvocation{
		mode:    testclient.ModeHTTPS,
		address: e2eSuite.testNetwork.Addresses.HTTPS,
		name:    allowedName,
		host:    allowedName,
	})
	requireResetFailure(t, result)
	requireDenied(t, host, "unclassified", "sni")
}

func testAllowedHostToUnrelatedIP(t *testing.T) {
	t.Helper()

	host := newSecurityHost(t)
	egressRule(t, "allow", host, allowedName)

	result := runClient(t, host, clientInvocation{
		mode:    testclient.ModeHTTP,
		address: e2eSuite.testNetwork.Addresses.HTTP,
		host:    allowedName,
	})
	requireForbidden(t, result, host, e2eSuite.testNetwork.Addresses.HTTP, "unclassified")
	requireDenied(t, host, "unclassified", "host")
}

func testGuestListenerNotPublished(t *testing.T) {
	t.Helper()
	testGuestListener(t, false)
}

func testGuestHostNetworkListenerNotPublished(t *testing.T) {
	t.Helper()
	testGuestListener(t, true)
}

func testGuestListener(t *testing.T, hostNetwork bool) {
	t.Helper()

	host := newSecurityHost(t)
	port := unusedPhysicalPort(t)
	containerName := fmt.Sprintf("sbxr-e2e-listen-%x-%d", os.Getpid(), port)

	networkArgs := []string(nil)
	if hostNetwork {
		networkArgs = []string{"--network=host"}
	}

	stop := startReadyListener(t, host, containerName, port, networkArgs)
	t.Cleanup(stop)

	result := e2eSuite.docker(
		t,
		host,
		"exec",
		containerName,
		"/sbxr-e2e-client",
		"-mode",
		testclient.ModeTCP,
		"-address",
		net.JoinHostPort("127.0.0.1", strconv.Itoa(port)),
	)
	requireJSON(t, result.stdout)

	for _, physicalAddress := range []string{"127.0.0.1", e2eSuite.hostIP} {
		dialer := net.Dialer{Timeout: time.Second}

		connection, err := dialer.DialContext(
			t.Context(),
			"tcp4",
			net.JoinHostPort(physicalAddress, strconv.Itoa(port)),
		)
		if err == nil {
			_ = connection.Close()

			t.Fatalf("guest listener appeared on physical host address %s port %d", physicalAddress, port)
		}
	}
}

type clientInvocation struct {
	mode        string
	address     string
	name        string
	host        string
	path        string
	addHostName string
	ech         bool
	privileged  bool
	hostNetwork bool
	user        string
	clientArgs  []string
}

func runClient(t *testing.T, host string, invocation clientInvocation) testclient.Result {
	t.Helper()

	result := e2eSuite.docker(t, host, clientDockerArgs(invocation)...)

	var decoded testclient.Result
	if err := json.Unmarshal([]byte(result.stdout), &decoded); err != nil {
		t.Fatalf("decode e2e client output: %v\n%s", err, result.stdout)
	}

	return decoded
}

func runClientFailure(t *testing.T, host string, invocation clientInvocation) commandResult {
	t.Helper()
	return e2eSuite.dockerFailure(t, host, clientDockerArgs(invocation)...)
}

func clientDockerArgs(invocation clientInvocation) []string {
	arguments := []string{"run", "--rm", "--pull=never"}
	if invocation.privileged {
		arguments = append(arguments, "--privileged")
	}

	if invocation.hostNetwork {
		arguments = append(arguments, "--network=host")
	}

	if invocation.user != "" {
		arguments = append(arguments, "--user", invocation.user)
	}

	if invocation.addHostName != "" {
		arguments = append(arguments, "--add-host", invocation.addHostName+":"+e2eSuite.hostIP)
	}

	arguments = append(
		arguments,
		e2eSuite.images[clientRepository],
		"-mode",
		invocation.mode,
		"-timeout",
		clientTimeout,
	)
	if invocation.address != "" {
		arguments = append(arguments, "-address", invocation.address)
	}

	if invocation.name != "" {
		arguments = append(arguments, "-name", invocation.name)
	}

	if invocation.host != "" {
		arguments = append(arguments, "-host", invocation.host)
	}

	if invocation.path != "" {
		arguments = append(arguments, "-path", invocation.path)
	}

	if invocation.ech {
		arguments = append(arguments, "-ech")
	}

	return append(arguments, invocation.clientArgs...)
}

func newSecurityHost(t *testing.T) string {
	t.Helper()

	sequence := securityHostSequence.Add(1)
	host := fmt.Sprintf("e2e-s%x-%02d", os.Getpid(), sequence)
	e2eSuite.hosts = append(e2eSuite.hosts, host)
	e2eSuite.writeSecurityHostConfig(t, host)

	result := e2eSuite.cli(t, "host", "create", host, "--yes", "--json")
	requireJSON(t, result.stdout)
	t.Cleanup(func() {
		removeSecurityHost(t, host)
	})

	for _, image := range []string{
		e2eSuite.images[clientRepository],
		e2eSuite.images[busyboxRepository],
	} {
		e2eSuite.docker(t, host, "pull", image)
	}

	egressRule(t, "remove", host, e2eSuite.hostIP+"/32")

	return host
}

func (s *suite) writeSecurityHostConfig(t *testing.T, host string) {
	t.Helper()

	content := fmt.Sprintf(`# yaml-language-server: $schema=https://schemas.sbxr.dev/v1/host.json
version: 1
idle_timeout: 1h
registry_mirrors:
  - %s
presets: []
egress:
  allow:
    - %s/32
ports:
  allow:
    - 20000-65535
`, s.registryURL, s.hostIP)
	if err := os.WriteFile(hostConfigPath(host), []byte(content), 0o600); err != nil {
		t.Fatalf("write security host config: %v", err)
	}
}

func removeSecurityHost(t *testing.T, host string) {
	t.Helper()

	if t.Failed() {
		if err := e2eSuite.collectHostArtifacts(host); err != nil {
			t.Errorf("collect security host %s artifacts: %v", host, err)
		}
	}

	result, err := e2eSuite.execute(
		context.Background(),
		e2eSuite.commandTimeout,
		nil,
		e2eSuite.binary,
		"host",
		"remove",
		host,
		"--yes",
		"--json",
	)
	if err != nil {
		t.Errorf("remove security host %s: %v\n%s%s", host, err, result.stdout, result.stderr)

		return
	}

	e2eSuite.removedHosts[host] = true
}

func closePrimaryPolicy(t *testing.T) {
	t.Helper()

	host := e2eSuite.primaryHost
	e2eSuite.docker(t, host, "pull", e2eSuite.images[clientRepository])
	t.Cleanup(func() {
		egressRuleCleanup(t, "allow", host, e2eSuite.hostIP+"/32")
	})
	egressRule(t, "remove", host, e2eSuite.hostIP+"/32")
}

func egressRule(t *testing.T, action, host, rule string) {
	t.Helper()

	result := e2eSuite.cli(t, "egress", action, rule, "--host", host, "--json")
	requireJSON(t, result.stdout)
}

func egressRuleCleanup(t *testing.T, action, host, rule string) {
	t.Helper()

	result, err := e2eSuite.execute(
		context.Background(),
		cleanupTimeout,
		nil,
		e2eSuite.binary,
		"egress",
		action,
		rule,
		"--host",
		host,
		"--json",
	)
	if err != nil {
		t.Errorf("egress cleanup %s %s on %s: %v\n%s%s", action, rule, host, err, result.stdout, result.stderr)
	}
}

func requireDenied(t *testing.T, host, reason, nameSource string) {
	t.Helper()
	requireDeniedDestination(t, host, reason, nameSource, "")
}

func requireDeniedDestination(t *testing.T, host, reason, nameSource, destination string) {
	t.Helper()

	result := e2eSuite.cli(t, "egress", "denied", "--host", host, "--json")

	var value any
	if err := json.Unmarshal([]byte(result.stdout), &value); err != nil {
		t.Fatalf("decode egress denied output: %v\n%s", err, result.stdout)
	}

	var matches []deniedRecord
	collectDeniedRecords(value, &matches)

	var latest deniedRecord

	found := false

	for _, record := range matches {
		if record.Host != host ||
			record.Reason != reason ||
			record.NameSource != nameSource ||
			(destination != "" && record.Destination != destination) {
			continue
		}

		if !found || record.ID > latest.ID {
			latest = record
			found = true
		}
	}

	if !found {
		t.Fatalf(
			"egress denied has no host=%q reason=%q name_source=%q dst=%q record:\n%s",
			host,
			reason,
			nameSource,
			destination,
			result.stdout,
		)
	}
}

func collectDeniedRecords(value any, records *[]deniedRecord) {
	switch typed := value.(type) {
	case []any:
		for _, item := range typed {
			collectDeniedRecords(item, records)
		}
	case map[string]any:
		reason, hasReason := typed["reason"].(string)
		nameSource, hasNameSource := typed["name_source"].(string)

		host, hasHost := typed["host"].(string)
		if hasReason && hasNameSource && hasHost {
			*records = append(*records, deniedRecord{
				ID:          jsonUint64(typed["id"]),
				Host:        host,
				Reason:      reason,
				NameSource:  nameSource,
				Name:        jsonString(typed["name"]),
				Destination: jsonString(typed["dst"]),
			})
		}

		for _, item := range typed {
			collectDeniedRecords(item, records)
		}
	}
}

func jsonUint64(value any) uint64 {
	switch typed := value.(type) {
	case float64:
		if typed >= 0 {
			return uint64(typed)
		}
	case json.Number:
		parsed, err := strconv.ParseUint(string(typed), 10, 64)
		if err == nil {
			return parsed
		}
	}

	return 0
}

func jsonString(value any) string {
	text, _ := value.(string)
	return text
}

func requireForbidden(t *testing.T, result testclient.Result, host, destination, reason string) {
	t.Helper()

	if result.Status != 403 {
		t.Fatalf("plain HTTP denial status = %d, want 403: %+v", result.Status, result)
	}

	for _, want := range []string{host, destination, reason, "sbxr egress allow"} {
		if !strings.Contains(result.Body, want) {
			t.Fatalf("plain HTTP 403 body does not contain %q: %q", want, result.Body)
		}
	}
}

func requireResetFailure(t *testing.T, result commandResult) {
	t.Helper()

	combined := strings.ToLower(result.stdout + result.stderr)
	if !strings.Contains(combined, "reset") && !strings.Contains(combined, "refused") {
		t.Fatalf("denied TCP flow did not fail with a reset: %s", combined)
	}
}

func requireDropFailure(t *testing.T, result commandResult) {
	t.Helper()

	combined := strings.ToLower(result.stdout + result.stderr)
	if !strings.Contains(combined, "timeout") && !strings.Contains(combined, "deadline exceeded") {
		t.Fatalf("denied UDP flow did not time out as a drop: %s", combined)
	}
}

func requireConnectionFailure(t *testing.T, result commandResult) {
	t.Helper()

	combined := strings.ToLower(result.stdout + result.stderr)
	for _, expected := range []string{"reset", "refused", "not permitted", "timeout", "timed out", "deadline"} {
		if strings.Contains(combined, expected) {
			return
		}
	}

	t.Fatalf("connection did not fail with an expected network error: %s", combined)
}

func fixtureAddress(t *testing.T, address, host string) string {
	t.Helper()
	return net.JoinHostPort(host, fixturePort(t, address))
}

func fixturePort(t *testing.T, address string) string {
	t.Helper()

	_, port, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatalf("split fixture address %q: %v", address, err)
	}

	return port
}

func hostConfigPath(host string) string {
	return filepath.Join(environmentValue(e2eSuite.env, "XDG_CONFIG_HOME"), "sbxr", "hosts", host+".yaml")
}

func guestBootID(t *testing.T, host string) string {
	t.Helper()

	result := e2eSuite.docker(
		t,
		host,
		"run",
		"--rm",
		"--pull=never",
		e2eSuite.images[busyboxRepository],
		"cat",
		"/proc/sys/kernel/random/boot_id",
	)

	return strings.TrimSpace(result.stdout)
}

func dockerCommand(host string, arguments ...string) []string {
	command := make([]string, 0, len(arguments)+2)
	command = append(command, "--context", "sbxr-"+host)
	command = append(command, arguments...)

	return command
}

func unusedPhysicalPort(t *testing.T) int {
	t.Helper()

	listenConfig := net.ListenConfig{}

	loopbackListener, err := listenConfig.Listen(t.Context(), "tcp4", net.JoinHostPort("127.0.0.1", "0"))
	if err != nil {
		t.Fatalf("select unused physical-host loopback port: %v", err)
	}

	port := loopbackListener.Addr().(*net.TCPAddr).Port

	physicalListener, err := listenConfig.Listen(
		t.Context(),
		"tcp4",
		net.JoinHostPort(e2eSuite.hostIP, strconv.Itoa(port)),
	)
	if err != nil {
		_ = loopbackListener.Close()

		t.Fatalf("reserve selected port on physical-host address: %v", err)
	}

	if err := physicalListener.Close(); err != nil {
		_ = loopbackListener.Close()

		t.Fatalf("release physical-host address port: %v", err)
	}

	if err := loopbackListener.Close(); err != nil {
		t.Fatalf("release unused physical-host port: %v", err)
	}

	return port
}

func startReadyListener(
	t *testing.T,
	host string,
	containerName string,
	port int,
	networkArguments []string,
) func() {
	t.Helper()

	arguments := dockerCommand(
		host,
		"run",
		"--rm",
		"--name",
		containerName,
		"--pull=never",
		"--privileged",
	)
	arguments = append(arguments, networkArguments...)
	arguments = append(
		arguments,
		e2eSuite.images[clientRepository],
		"-listen",
		net.JoinHostPort("0.0.0.0", strconv.Itoa(port)),
	)

	ctx, cancel := context.WithCancel(t.Context())
	command := exec.CommandContext(ctx, "docker", arguments...)
	command.Dir = e2eSuite.repoRoot
	command.Env = e2eSuite.env

	stdout, err := command.StdoutPipe()
	if err != nil {
		cancel()

		t.Fatalf("open listener container stdout: %v", err)
	}

	var stderr bytes.Buffer

	command.Stderr = &stderr
	if err := command.Start(); err != nil {
		cancel()

		t.Fatalf("start listener container: %v", err)
	}

	ready := make(chan string, 1)

	go func() {
		line, readErr := bufio.NewReader(stdout).ReadString('\n')
		if readErr != nil {
			ready <- "error: " + readErr.Error()

			return
		}

		ready <- strings.TrimSpace(line)
	}()

	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()

	select {
	case message := <-ready:
		if message != "READY" {
			cancel()

			_ = command.Wait()

			t.Fatalf("listener container readiness = %q, stderr: %s", message, stderr.String())
		}
	case <-timer.C:
		cancel()

		_ = command.Wait()

		t.Fatalf("listener container did not become ready: %s", stderr.String())
	}

	return func() {
		e2eSuite.dockerCleanup(t, host, "rm", "--force", containerName)

		waitErr := command.Wait()

		cancel()

		if waitErr != nil &&
			!errors.Is(waitErr, context.Canceled) &&
			!isForcedContainerExit(waitErr) {
			t.Errorf("wait for listener container: %v: %s", waitErr, stderr.String())
		}

		e2eSuite.recordCommand(fmt.Sprintf("$ docker %s\n%s", strings.Join(arguments, " "), stderr.String()))
	}
}

func isForcedContainerExit(err error) bool {
	exitError, ok := errors.AsType[*exec.ExitError](err)
	if !ok {
		return false
	}

	if exitError.ExitCode() == 137 {
		return true
	}

	status, ok := exitError.Sys().(syscall.WaitStatus)

	return ok && status.Signaled() && status.Signal() == syscall.SIGKILL
}
