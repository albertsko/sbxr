package daemon

import (
	"bufio"
	"bytes"
	"encoding/json/v2"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/audit"
	"github.com/albertsko/sbxr/internal/host/egress/policy"
	"github.com/albertsko/sbxr/internal/local/jsonrpc"
	"github.com/albertsko/sbxr/internal/proto/api"
)

const (
	testBlockedName = "blocked.example"
	testEgressRule  = "example.com"
)

func TestJSONRPCEgressLifecycle(t *testing.T) {
	t.Parallel()

	service, done := startTestDaemon(t)

	var create api.HostCreateResult
	callRPC(
		t,
		service.SocketPath(),
		1,
		api.MethodHostCreate,
		api.HostCreateRequest{Name: testHostName},
		&create,
	)

	var initial api.EgressListResult
	callRPC(
		t,
		service.SocketPath(),
		2,
		api.MethodEgressList,
		api.EgressListRequest{Host: testHostName},
		&initial,
	)

	if initial.Host != testHostName || initial.Generation == 0 || len(initial.Rules) == 0 {
		t.Fatalf("Egress.List result = %+v, want default effective rules", initial)
	}

	var dryRun api.EgressAllowResult
	callRPC(
		t,
		service.SocketPath(),
		3,
		api.MethodEgressAllow,
		api.EgressAllowRequest{
			Host:   testHostName,
			Rule:   "Example.COM.",
			DryRun: true,
		},
		&dryRun,
	)

	if !dryRun.Changed || dryRun.Rule != testEgressRule || dryRun.Diff == "" {
		t.Fatalf("dry-run Egress.Allow result = %+v", dryRun)
	}

	var afterDryRun api.EgressListResult
	callRPC(
		t,
		service.SocketPath(),
		4,
		api.MethodEgressList,
		api.EgressListRequest{Host: testHostName},
		&afterDryRun,
	)

	if hasTestEgressRule(afterDryRun.Rules, "allow") {
		t.Fatal("dry-run Egress.Allow changed the effective policy")
	}

	var allowed api.EgressAllowResult
	callRPC(
		t,
		service.SocketPath(),
		5,
		api.MethodEgressAllow,
		api.EgressAllowRequest{
			Host:   testHostName,
			Rule:   "Example.COM.",
			DryRun: false,
		},
		&allowed,
	)

	if !allowed.Changed || allowed.Rule != testEgressRule {
		t.Fatalf("Egress.Allow result = %+v", allowed)
	}

	var afterAllow api.EgressListResult
	callRPC(
		t,
		service.SocketPath(),
		6,
		api.MethodEgressList,
		api.EgressListRequest{Host: testHostName},
		&afterAllow,
	)

	if !hasTestEgressRule(afterAllow.Rules, "allow") {
		t.Fatalf("Egress.List rules after allow = %+v", afterAllow.Rules)
	}

	var denied api.EgressDenyResult
	callRPC(
		t,
		service.SocketPath(),
		7,
		api.MethodEgressDeny,
		api.EgressDenyRequest{
			Host:   testHostName,
			Rule:   testEgressRule,
			DryRun: false,
		},
		&denied,
	)

	if !denied.Changed {
		t.Fatalf("Egress.Deny result = %+v", denied)
	}

	var afterDeny api.EgressListResult
	callRPC(
		t,
		service.SocketPath(),
		8,
		api.MethodEgressList,
		api.EgressListRequest{Host: testHostName},
		&afterDeny,
	)

	if hasTestEgressRule(afterDeny.Rules, "allow") ||
		!hasTestEgressRule(afterDeny.Rules, "deny") {
		t.Fatalf("Egress.List rules after deny = %+v", afterDeny.Rules)
	}

	service.appendAudit(testAuditEvent(
		"192.0.2.80:443",
		testBlockedName,
		"dns",
		policy.ReasonDefaultDeny.String(),
	))

	var auditResult api.EgressDeniedResult
	callRPC(
		t,
		service.SocketPath(),
		9,
		api.MethodEgressDenied,
		api.EgressDeniedRequest{
			Filter: api.EgressDeniedFilter{
				Host:   testHostName,
				Kind:   auditKindFlow,
				Proto:  auditProtoTCP,
				Reason: policy.ReasonDefaultDeny.String(),
			},
			Cursor: 0,
			Limit:  10,
			Follow: false,
		},
		&auditResult,
	)

	if len(auditResult.Events) != 1 ||
		auditResult.Events[0].NameSource != "dns" ||
		auditResult.Cursor == 0 {
		t.Fatalf("Egress.Denied result = %+v", auditResult)
	}

	service.appendAudit(testDNSAuditEvent(testBlockedName, policy.ReasonDefaultDeny.String()))

	var allowLast api.EgressAllowLastResult
	callRPC(
		t,
		service.SocketPath(),
		10,
		api.MethodEgressAllowLast,
		api.EgressAllowLastRequest{
			Host:   testHostName,
			DryRun: true,
		},
		&allowLast,
	)

	if allowLast.Rule != testBlockedName || !allowLast.Changed || allowLast.Diff == "" {
		t.Fatalf("Egress.AllowLast result = %+v", allowLast)
	}

	const deniedIP = "198.51.100.44"

	service.appendAudit(testAuditEvent(
		deniedIP+":443",
		"",
		auditNameSourceNone,
		policy.ReasonDefaultDeny.String(),
	))

	var allowLastIP api.EgressAllowLastResult
	callRPC(
		t,
		service.SocketPath(),
		11,
		api.MethodEgressAllowLast,
		api.EgressAllowLastRequest{
			Host:   testHostName,
			DryRun: true,
		},
		&allowLastIP,
	)

	if allowLastIP.Rule != deniedIP || !allowLastIP.Changed || allowLastIP.Diff == "" {
		t.Fatalf("Egress.AllowLast direct-IP result = %+v", allowLastIP)
	}

	service.appendAudit(testAuditEvent(
		"127.0.0.1:443",
		"",
		auditNameSourceNone,
		policy.ReasonFixedDeny.String(),
	))

	rpcErr := callRPCError(
		t,
		service.SocketPath(),
		12,
		api.MethodEgressAllowLast,
		api.EgressAllowLastRequest{
			Host:   testHostName,
			DryRun: true,
		},
	)
	if rpcErr.Data.Code != api.ErrorCodePolicyDenied {
		t.Fatalf("Egress.AllowLast fixed-deny error = %+v", rpcErr)
	}

	var removed api.EgressRemoveResult
	callRPC(
		t,
		service.SocketPath(),
		13,
		api.MethodEgressRemove,
		api.EgressRemoveRequest{
			Host:   testHostName,
			Rule:   testEgressRule,
			DryRun: false,
		},
		&removed,
	)

	if !removed.Changed {
		t.Fatalf("Egress.Remove result = %+v", removed)
	}

	var removeHost api.HostRemoveResult
	callRPC(
		t,
		service.SocketPath(),
		14,
		api.MethodHostRemove,
		api.HostRemoveRequest{Name: testHostName},
		&removeHost,
	)

	stopTestDaemon(t, service, done)
}

func TestEgressAllowSurvivesConcurrentReload(t *testing.T) {
	t.Parallel()

	service, _ := startTestDaemonWithReload(t, time.Hour)

	var create api.HostCreateResult
	callRPC(t, service.SocketPath(), 1, api.MethodHostCreate, api.HostCreateRequest{Name: testHostName}, &create)

	// Pause the first reload after it reads the old config.
	loaded := make(chan struct{})
	release := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseOnce)

	var calls atomic.Int32

	hook := func() {
		if calls.Add(1) == 1 {
			close(loaded)
			<-release
		}
	}

	service.reloadLoaded.Store(&hook)

	staleDone := make(chan error, 1)
	go func() { staleDone <- service.reloadAll(t.Context()) }()

	select {
	case <-loaded:
	case err := <-staleDone:
		t.Fatalf("reload returned before reading host config: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("reload did not read host config")
	}

	// A reload must hold reloadMu from its read to its apply, so no other reload can interleave.
	if service.reloadMu.TryLock() {
		service.reloadMu.Unlock()
		t.Fatal("a paused reload does not hold reloadMu")
	}

	allowDone := make(chan error, 1)

	go func() {
		_, err := service.allowEgress(
			t.Context(),
			api.EgressAllowRequest{Host: testHostName, Rule: testEgressRule, DryRun: false},
		)
		allowDone <- err
	}()

	// Give the allow time to write its file and wait for reloadMu before the stale reload applies.
	select {
	case err := <-allowDone:
		allowDone <- err
	case <-time.After(200 * time.Millisecond):
	}

	releaseOnce()

	for name, done := range map[string]chan error{"paused reload": staleDone, "allowEgress": allowDone} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s did not finish", name)
		}
	}

	listed, err := service.listEgress(testHostName)
	if err != nil {
		t.Fatal(err)
	}

	if !hasTestEgressRule(listed.Rules, "allow") {
		t.Fatalf("Egress.List after allow and a concurrent reload lacks %q", testEgressRule)
	}
}

func TestJSONRPCEgressDeniedFollowSwitchesToRawNDJSON(t *testing.T) {
	t.Parallel()

	service, done := startTestDaemon(t)

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", service.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	request := api.EgressDeniedRequest{
		Filter: api.EgressDeniedFilter{
			Host:   testHostName,
			Kind:   "",
			Proto:  "",
			Reason: "",
		},
		Cursor: 0,
		Limit:  10,
		Follow: true,
	}
	if err := jsonrpc.NewWriter(conn).WriteRequest(1, api.MethodEgressDenied, request); err != nil {
		t.Fatal(err)
	}

	var initial api.EgressDeniedResult

	buffered, err := jsonrpc.NewReader(conn).ReadSwitchResponse(1, &initial)
	if err != nil {
		t.Fatal(err)
	}

	if len(initial.Events) != 0 || initial.Cursor != 0 {
		t.Fatalf("initial Egress.Denied follow result = %+v", initial)
	}

	if err := service.audit.AppendLifecycle(audit.Lifecycle{
		Host: testHostName, Kind: audit.WakeFailed, Attempt: 1, RuntimeEpoch: 1,
		Reason: audit.Demand, Outcome: audit.TimedOut, Duration: 2 * time.Minute,
	}); err != nil {
		t.Fatal(err)
	}

	service.appendAudit(testAuditEvent(
		"198.51.100.80:443",
		"",
		auditNameSourceNone,
		policy.ReasonDefaultDeny.String(),
	))
	service.appendAudit(audit.Event{
		ID:         0,
		Time:       time.Time{},
		Host:       testHostName,
		Kind:       auditKindFlow,
		Proto:      auditProtoTCP,
		Dst:        "198.51.100.81:443",
		Name:       "",
		NameSource: auditNameSourceNone,
		Verdict:    policy.VerdictAllow.String(),
		Reason:     policy.ReasonAllowRule.String(),
		Rule:       "198.51.100.81",
		Generation: 3,
		Count:      0,
		Gap:        false,
		Error:      "",
	})

	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	line, err := bufio.NewReader(
		io.MultiReader(bytes.NewReader(buffered), conn),
	).ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}

	var event api.EgressAuditEvent
	if err := json.Unmarshal(bytes.TrimSpace(line), &event); err != nil {
		t.Fatalf("decode followed audit event: %v\n%s", err, line)
	}

	if event.Host != testHostName ||
		event.Dst != "198.51.100.80:443" ||
		event.Verdict != policy.VerdictDeny.String() ||
		event.NameSource != auditNameSourceNone {
		t.Fatalf("followed EgressAuditEvent = %+v", event)
	}

	if err := conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		t.Fatal(err)
	}

	stopTestDaemon(t, service, done)
}

func TestNarrowestAuditRuleUsesOnlyVerifiedNames(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		event  audit.Event
		expect string
	}{
		{
			name: "verified default denial",
			event: testAuditEvent(
				"192.0.2.80:443",
				testBlockedName,
				"dns",
				policy.ReasonDefaultDeny.String(),
			),
			expect: testBlockedName,
		},
		{
			name:   "DNS default denial",
			event:  testDNSAuditEvent(testBlockedName, policy.ReasonDefaultDeny.String()),
			expect: testBlockedName,
		},
		{
			name: "verified domain denial",
			event: func() audit.Event {
				event := testAuditEvent(
					"192.0.2.80:443",
					testBlockedName,
					"sni",
					policy.ReasonDenyRule.String(),
				)
				event.Rule = "*.example"

				return event
			}(),
			expect: testBlockedName,
		},
		{
			name: "unbound candidate with IP denial",
			event: func() audit.Event {
				event := testAuditEvent(
					"192.0.2.80:443",
					"unbound.example",
					"sni",
					policy.ReasonDenyRule.String(),
				)
				event.Rule = "192.0.2.0/24"

				return event
			}(),
			expect: "192.0.2.80",
		},
		{
			name: "UDP domain-only denial",
			event: testAuditEvent(
				"192.0.2.80:443",
				"bound.example",
				"dns",
				policy.ReasonUDPDomainOnly.String(),
			),
			expect: "192.0.2.80",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, err := narrowestAuditRule(test.event)
			if err != nil {
				t.Fatal(err)
			}

			if got != test.expect {
				t.Errorf("narrowestAuditRule() = %q, want %q", got, test.expect)
			}
		})
	}
}

func hasTestEgressRule(rules []api.EgressRule, verdict string) bool {
	for _, candidate := range rules {
		if candidate.Verdict == verdict && candidate.Rule == testEgressRule {
			return true
		}
	}

	return false
}

func testAuditEvent(dst, name, nameSource, reason string) audit.Event {
	return audit.Event{
		ID:         0,
		Time:       time.Time{},
		Host:       testHostName,
		Kind:       auditKindFlow,
		Proto:      auditProtoTCP,
		Dst:        dst,
		Name:       name,
		NameSource: nameSource,
		Verdict:    policy.VerdictDeny.String(),
		Reason:     reason,
		Rule:       "",
		Generation: 3,
		Count:      0,
		Gap:        false,
		Error:      "",
	}
}

func testDNSAuditEvent(name, reason string) audit.Event {
	return audit.Event{
		ID:         0,
		Time:       time.Time{},
		Host:       testHostName,
		Kind:       auditKindDNS,
		Proto:      auditKindDNS,
		Dst:        "",
		Name:       name,
		NameSource: auditKindDNS,
		Verdict:    policy.VerdictDeny.String(),
		Reason:     reason,
		Rule:       "",
		Generation: 3,
		Count:      0,
		Gap:        false,
		Error:      "",
	}
}

func callRPCError(
	t *testing.T,
	socketPath string,
	id jsonrpc.ID,
	method api.Method,
	params any,
) *jsonrpc.Error {
	t.Helper()

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	if err := jsonrpc.NewWriter(conn).WriteRequest(id, method, params); err != nil {
		t.Fatal(err)
	}

	err = jsonrpc.NewReader(conn).ReadResponse(id, nil)

	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok {
		t.Fatalf("%s error = %v, want JSON-RPC error", method, err)
	}

	return rpcErr
}
