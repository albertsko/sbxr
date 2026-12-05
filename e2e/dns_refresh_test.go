package e2e

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/testnet"
)

func testDNSRefresh(t *testing.T) {
	t.Helper()

	host := e2eSuite.primaryHost
	container := "sbxr-dns"
	e2eSuite.docker(t, host, "run", "-d", "--name", container, e2eSuite.images[busyboxRepository], "sleep", "300")
	t.Cleanup(func() { e2eSuite.dockerCleanup(t, host, "rm", "-f", container) })

	guestFile := func(path string) string {
		return e2eSuite.docker(t, host, "exec", container, "cat", path).stdout
	}

	const bootPath = "/proc/sys/kernel/random/boot_id"

	boot := guestFile(bootPath)
	resolv := guestFile("/etc/resolv.conf")

	const (
		freshName        = "refresh-fresh." + testnet.Zone
		heldName         = "refresh-held." + testnet.Zone
		unauthorizedName = "refresh-unauthorized." + testnet.Zone
		secondIP         = "198.51.100.29"
	)
	for _, name := range []string{freshName, heldName} {
		rule := strings.TrimSuffix(name, ".")
		egressRule(t, "allow", host, rule)
		t.Cleanup(func() { egressRuleCleanup(t, "remove", host, rule) })
	}

	lookup := func(name string) []string {
		// Query the guest gateway directly, bypassing container DNS caches and search domains.
		return []string{"exec", container, "nslookup", "-type=A", name, "10.200.0.1"}
	}

	answer := func(name string) string {
		return e2eSuite.docker(t, host, lookup(name)...).stdout
	}
	if !hasDNSAnswer(answer(freshName), e2eSuite.hostIP) {
		t.Fatal("guest did not receive the first authoritative server's answer")
	}

	second, err := e2eSuite.testNetwork.AddResolver(t.Context(), secondIP)
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(environmentValue(e2eSuite.env, "XDG_CONFIG_HOME"), "sbxr", "config.yaml")

	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	first := []byte(e2eSuite.testNetwork.Addresses.DNS)
	if bytes.Count(original, first) != 1 {
		t.Fatal("expected one existing DNS override")
	}

	t.Cleanup(func() {
		if err := writeAtomicTestFile(path, original); err != nil {
			t.Error(err)
		}
	})

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	started, sent, release := e2eSuite.testNetwork.HoldDNSReply(ctx, heldName)
	defer release()

	done := make(chan asyncResult, 1)

	go func() {
		out, err := e2eSuite.execute(ctx, 15*time.Second, nil, "docker", dockerCommand(host, lookup(heldName)...)...)
		done <- asyncResult{result: out, err: err}
	}()

	var arrived time.Time
	select {
	case arrived = <-started:
	case <-ctx.Done():
		t.Fatal("first authoritative server never received the held query")
	}

	if err := writeAtomicTestFile(path, bytes.Replace(original, first, []byte(second), 1)); err != nil {
		t.Fatal(err)
	}

	// The production upstream exchange expires after two seconds. A timeout is not stale-reply proof.
	deadline := arrived.Add(1800 * time.Millisecond)
	waitForFreshDNS(ctx, t, host, container, freshName, secondIP, arrived, deadline)
	release()

	select {
	case err := <-sent:
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("did not deliver a live late reply: err=%v elapsed=%s", err, time.Since(arrived))
		}
	case <-ctx.Done():
		t.Fatal("first authoritative server did not send the released answer")
	}

	select {
	case result := <-done:
		output := result.result.stdout + result.result.stderr
		if hasDNSAnswer(output, e2eSuite.hostIP) {
			t.Fatalf("guest accepted the old upstream reply: %s", output)
		}

		if result.err == nil && !hasDNSAnswer(output, secondIP) {
			t.Fatalf("successful held lookup returned neither a fresh answer nor a DNS failure: %s", output)
		}

		if result.err != nil && !strings.Contains(output, "timed out") && !strings.Contains(output, "SERVFAIL") {
			t.Fatalf("held lookup failed for an unexpected reason: %v: %s", result.err, output)
		}
	case <-ctx.Done():
		t.Fatal("guest did not complete the held lookup")
	}

	if !hasDNSAnswer(answer(heldName), secondIP) {
		t.Fatal("fresh lookup of held name did not return the new upstream's answer")
	}

	negative := e2eSuite.dockerFailure(t, host, lookup(unauthorizedName)...)
	if !strings.Contains(negative.stdout+negative.stderr, "REFUSED") {
		t.Fatal("unlisted name resolving to the same second address was not refused")
	}

	if guestFile(bootPath) != boot || guestFile("/etc/resolv.conf") != resolv {
		t.Fatal("DNS refresh changed the guest boot or container resolver configuration")
	}
}

func waitForFreshDNS(
	ctx context.Context,
	t *testing.T,
	host, container, name, want string,
	arrived, deadline time.Time,
) {
	t.Helper()

	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	// A query crossing the resolver change may lose its reply. Do not wait for nslookup's next retry.
	const probe = `read -r start rest </proc/uptime
echo "guest probe start=$start"
nslookup -type=A -retry=1 -timeout=1 "$1" 10.200.0.1
status=$?
read -r end rest </proc/uptime
echo "guest lookup end=$end"
exit "$status"`

	args := dockerCommand(host, "exec", container, "sh", "-c", probe, "probe", name)

	for ctx.Err() == nil {
		start := time.Since(arrived)
		out, err := e2eSuite.execute(ctx, 400*time.Millisecond, nil, "docker", args...)
		end := time.Now()
		fresh := hasDNSAnswer(out.stdout, want)
		t.Logf("DNS probe start=%s docker exit=%s fresh=%t err=%v\n%s%s",
			start, end.Sub(arrived), fresh, err, out.stdout, out.stderr)

		if err == nil && fresh && end.Before(deadline) {
			return
		}

		if err != nil && !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}

		select {
		case <-ctx.Done():
		case <-time.After(25 * time.Millisecond):
		}
	}

	t.Fatal("no fresh answer while the old upstream exchange was still live")
}

func hasDNSAnswer(output, want string) bool {
	for line := range strings.SplitSeq(output, "\n") {
		if fields := strings.Fields(
			line,
		); len(fields) >= 2 && fields[0] == "Address:" &&
			fields[len(fields)-1] == want {
			return true
		}
	}

	return false
}
