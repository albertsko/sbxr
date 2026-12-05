package creds

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testHostID              = "host-id"
	testCredentialName      = "api"
	testDomain              = "example.com"
	testAuthorizationHeader = "Authorization"
	testBearerTemplate      = "Bearer {secret}"
	testBearerOne           = "Bearer one"
)

func TestManagerReplaceMatchAndResolve(t *testing.T) {
	t.Parallel()

	manager := newTestManager(t, Options{HostID: testHostID})
	first := commandRule(t, "bearer", "EXAMPLE.COM.", "authorization", testBearerTemplate, "r1", 5*time.Minute, "one")
	second := commandRule(t, "custom", testDomain, "x-api-key", "{secret}", "r1", 5*time.Minute, "two")

	if err := manager.Replace(1, []Rule{second, first}); err != nil {
		t.Fatal(err)
	}

	generation, names, ok := manager.Match("Example.Com.")
	if !ok || generation != 1 || strings.Join(names, ",") != "bearer,custom" {
		t.Fatalf("Match() = %d, %v, %t, want 1, [bearer custom], true", generation, names, ok)
	}

	values, err := manager.ResolveOrigin(t.Context(), testDomain, generation)
	if err != nil {
		t.Fatal(err)
	}

	if got := values[testAuthorizationHeader]; got != testBearerOne {
		t.Errorf("Authorization = %q, want Bearer one", got)
	}

	if got := values["X-Api-Key"]; got != "two" {
		t.Errorf("X-Api-Key = %q, want two", got)
	}

	values[testAuthorizationHeader] = "caller mutation"

	again, err := manager.ResolveOrigin(t.Context(), testDomain, generation)
	if err != nil {
		t.Fatal(err)
	}

	if got := again[testAuthorizationHeader]; got != testBearerOne {
		t.Errorf("fresh Authorization = %q, want Bearer one", got)
	}

	duplicate := second
	duplicate.Name = "duplicate"

	duplicate.Header = testAuthorizationHeader
	if err := manager.Replace(2, []Rule{first, duplicate}); err == nil {
		t.Fatal("Replace() accepted a duplicate canonical domain/header pair")
	}

	if gotGeneration, _, gotOK := manager.Match(testDomain); !gotOK || gotGeneration != generation {
		t.Errorf("invalid replacement changed active generation to %d, ok %t", gotGeneration, gotOK)
	}

	failing := first

	failing.Source = failedCommandSource(t)
	if err := manager.Replace(2, []Rule{failing, second}); err != nil {
		t.Fatal(err)
	}

	retained, err := manager.ResolveOrigin(t.Context(), testDomain, 2)
	if err != nil {
		t.Fatal(err)
	}

	if got := retained[testAuthorizationHeader]; got != testBearerOne {
		t.Errorf("retained Authorization = %q, want Bearer one", got)
	}

	changed := commandRule(t, "bearer", testDomain, "authorization", testBearerTemplate, "r2", 5*time.Minute, "new")
	if err := manager.Replace(3, []Rule{changed}); err != nil {
		t.Fatal(err)
	}

	if _, err := manager.ResolveOrigin(t.Context(), testDomain, 2); failureCode(err) != codeStaleGeneration {
		t.Fatalf("old generation error = %v, want stale_generation", err)
	}

	replaced, err := manager.ResolveOrigin(t.Context(), testDomain, 3)
	if err != nil {
		t.Fatal(err)
	}

	if got := replaced[testAuthorizationHeader]; got != "Bearer new" {
		t.Errorf("replaced Authorization = %q, want Bearer new", got)
	}
}

func TestManagerReturnsNoPartialMapOnFailure(t *testing.T) {
	t.Parallel()

	manager := newTestManager(t, Options{HostID: testHostID})
	good := commandRule(t, "a-good", testDomain, "authorization", testBearerTemplate, "r1", time.Minute, "secret")
	bad := good
	bad.Name = "b-bad"
	bad.Header = "X-Api-Key"
	bad.Revision = "r2"
	bad.Source = failedCommandSource(t)

	if err := manager.Replace(1, []Rule{good, bad}); err != nil {
		t.Fatal(err)
	}

	values, err := manager.ResolveOrigin(t.Context(), testDomain, 1)
	if failureCode(err) != codeCommandFailed {
		t.Fatalf("ResolveOrigin() error = %v, want command_failed", err)
	}

	if values != nil {
		t.Errorf("ResolveOrigin() returned partial values: %v", values)
	}
}

func TestManagerTestBypassesCache(t *testing.T) {
	t.Parallel()

	dir := physicalTempDir(t)
	countPath := filepath.Join(dir, "count")
	script := writeExecutable(t, dir, "count-source", `#!/bin/sh
printf 'x\n' >> "$1"
printf 'secret'
`)

	source, err := NewCommandSource([]string{script, countPath}, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}

	manager := newTestManager(t, Options{HostID: testHostID})

	rule := Rule{
		Name: testCredentialName, Domain: testDomain, Header: testAuthorizationHeader, Template: testBearerTemplate,
		Revision: "r1", TTL: time.Minute, Source: source,
	}
	if err := manager.Replace(1, []Rule{rule}); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		if _, err := manager.ResolveOrigin(t.Context(), testDomain, 1); err != nil {
			t.Fatal(err)
		}
	}

	for range 2 {
		if err := manager.Test(t.Context(), testCredentialName); err != nil {
			t.Fatal(err)
		}
	}

	if got := countLines(t, countPath); got != 3 {
		t.Errorf("source executions = %d, want one cached resolution plus two tests", got)
	}
}

func TestManagerDoesNotCacheFailuresOrZeroTTL(t *testing.T) {
	t.Parallel()

	dir := physicalTempDir(t)
	failedCountPath := filepath.Join(dir, "failed-count")
	failedScript := writeExecutable(t, dir, "failed-source", `#!/bin/sh
printf 'x\n' >> "$1"
exit 1
`)

	failedSource, err := NewCommandSource([]string{failedScript, failedCountPath}, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}

	manager := newTestManager(t, Options{HostID: testHostID})
	failed := Rule{
		Name: "failed", Domain: "failed.example", Header: testAuthorizationHeader, Template: testBearerTemplate,
		Revision: "r1", TTL: time.Minute, Source: failedSource,
	}

	zeroCountPath := filepath.Join(dir, "zero-count")
	zeroScript := writeExecutable(t, dir, "zero-source", `#!/bin/sh
printf 'x\n' >> "$1"
printf 'secret'
`)

	zeroSource, err := NewCommandSource([]string{zeroScript, zeroCountPath}, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}

	zero := Rule{
		Name: "zero", Domain: "zero.example", Header: testAuthorizationHeader, Template: testBearerTemplate,
		Revision: "r1", TTL: 0, Source: zeroSource,
	}

	if err := manager.Replace(1, []Rule{failed, zero}); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		if _, err := manager.ResolveOrigin(t.Context(), "failed.example", 1); failureCode(err) != codeCommandFailed {
			t.Fatalf("failed source error = %v, want command_failed", err)
		}

		if _, err := manager.ResolveOrigin(t.Context(), "zero.example", 1); err != nil {
			t.Fatal(err)
		}
	}

	if got := countLines(t, failedCountPath); got != 2 {
		t.Errorf("failed source executions = %d, want 2", got)
	}

	if got := countLines(t, zeroCountPath); got != 2 {
		t.Errorf("zero-TTL source executions = %d, want 2", got)
	}
}

func TestManagerCoalescesRealConcurrentResolution(t *testing.T) {
	t.Parallel()

	dir := physicalTempDir(t)
	startedPath := filepath.Join(dir, "started")
	releasePath := filepath.Join(dir, "release")

	t.Cleanup(func() {
		_ = os.WriteFile(releasePath, nil, 0o600)
	})

	script := writeExecutable(t, dir, "gated-source", `#!/bin/sh
printf 'x\n' >> "$1"
while [ ! -f "$2" ]; do
  sleep 0.01
done
printf 'coalesced'
`)

	source, err := NewCommandSource([]string{script, startedPath, releasePath}, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}

	manager := newTestManager(t, Options{HostID: testHostID, ResolveTimeout: 4 * time.Second})

	rule := Rule{
		Name: testCredentialName, Domain: testDomain, Header: testAuthorizationHeader, Template: testBearerTemplate,
		Revision: "r1", TTL: time.Minute, Source: source,
	}
	if err := manager.Replace(1, []Rule{rule}); err != nil {
		t.Fatal(err)
	}

	const callers = 20

	start := make(chan struct{})
	results := make(chan error, callers)

	var callersWG sync.WaitGroup
	for range callers {
		callersWG.Go(func() {
			<-start

			values, resolveErr := manager.ResolveOrigin(t.Context(), testDomain, 1)
			if resolveErr == nil && values[testAuthorizationHeader] != "Bearer coalesced" {
				resolveErr = errors.New("resolved header has an unexpected value")
			}

			results <- resolveErr
		})
	}

	close(start)
	waitForLineCount(t, startedPath, 1)

	if err := os.WriteFile(releasePath, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	callersWG.Wait()
	close(results)

	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}

	if got := countLines(t, startedPath); got != 1 {
		t.Errorf("coalesced source executions = %d, want 1", got)
	}
}

func TestManagerInvalidationCancelsRealResolution(t *testing.T) {
	t.Parallel()

	dir := physicalTempDir(t)
	startedPath := filepath.Join(dir, "started")
	pidPath := filepath.Join(dir, "pid")
	releasePath := filepath.Join(dir, "release")

	t.Cleanup(func() {
		_ = os.WriteFile(releasePath, nil, 0o600)
	})

	script := writeExecutable(t, dir, "blocked-source", `#!/bin/sh
printf '%s' "$$" > "$1"
printf 'x\n' >> "$2"
while [ ! -f "$3" ]; do
  sleep 0.01
done
printf 'old'
`)

	oldSource, err := NewCommandSource([]string{script, pidPath, startedPath, releasePath}, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}

	manager := newTestManager(t, Options{HostID: testHostID, ResolveTimeout: 4 * time.Second})

	oldRule := Rule{
		Name: testCredentialName, Domain: testDomain, Header: testAuthorizationHeader, Template: testBearerTemplate,
		Revision: "r1", TTL: time.Minute, Source: oldSource,
	}
	if err := manager.Replace(1, []Rule{oldRule}); err != nil {
		t.Fatal(err)
	}

	result := make(chan error, 1)

	go func() {
		_, resolveErr := manager.ResolveOrigin(t.Context(), testDomain, 1)
		result <- resolveErr
	}()

	waitForLineCount(t, startedPath, 1)

	newRule := commandRule(
		t,
		testCredentialName,
		testDomain,
		"authorization",
		testBearerTemplate,
		"r2",
		time.Minute,
		"new",
	)
	if err := manager.Replace(2, []Rule{newRule}); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-result:
		if failureCode(err) != codeStaleGeneration {
			t.Fatalf("invalidated resolution error = %v, want stale_generation", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("invalidated resolution did not stop")
	}

	data, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}

	pid, err := strconv.Atoi(string(data))
	if err != nil {
		t.Fatal(err)
	}

	waitForProcessExit(t, pid)

	values, err := manager.ResolveOrigin(t.Context(), testDomain, 2)
	if err != nil {
		t.Fatal(err)
	}

	if got := values[testAuthorizationHeader]; got != "Bearer new" {
		t.Errorf("new generation Authorization = %q, want Bearer new", got)
	}
}

func TestManagerBoundsRealConcurrentResolutions(t *testing.T) {
	t.Parallel()

	dir := physicalTempDir(t)
	startedPath := filepath.Join(dir, "started")
	releasePath := filepath.Join(dir, "release")

	t.Cleanup(func() {
		_ = os.WriteFile(releasePath, nil, 0o600)
	})

	script := writeExecutable(t, dir, "worker-source", `#!/bin/sh
printf '%s\n' "$1" >> "$2"
while [ ! -f "$3" ]; do
  sleep 0.01
done
printf 'secret'
`)

	manager := newTestManager(t, Options{
		HostID: testHostID, MaxConcurrent: 2, ResolveTimeout: 4 * time.Second,
	})
	rules := make([]Rule, 3)

	for index, name := range []string{"one", "two", "three"} {
		source, err := NewCommandSource([]string{script, name, startedPath, releasePath}, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}

		rules[index] = Rule{
			Name: name, Domain: name + ".example", Header: testAuthorizationHeader, Template: testBearerTemplate,
			Revision: "r1", TTL: time.Minute, Source: source,
		}
	}

	if err := manager.Replace(1, rules); err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	results := make(chan error, len(rules))

	var callers sync.WaitGroup
	for _, rule := range rules {
		callers.Go(func() {
			<-start

			results <- manager.Test(t.Context(), rule.Name)
		})
	}

	close(start)

	waitForLineCount(t, startedPath, 2)

	timer := time.NewTimer(200 * time.Millisecond)
	<-timer.C

	if got := countLines(t, startedPath); got != 2 {
		t.Fatalf("simultaneous source starts = %d, want worker limit 2", got)
	}

	if err := os.WriteFile(releasePath, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	callers.Wait()
	close(results)

	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}

	if got := countLines(t, startedPath); got != 3 {
		t.Errorf("total source starts = %d, want 3", got)
	}
}

func TestManagerCloseRejectsWork(t *testing.T) {
	t.Parallel()

	manager, err := New(Options{HostID: testHostID})
	if err != nil {
		t.Fatal(err)
	}

	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}

	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}

	if _, _, ok := manager.Match(testDomain); ok {
		t.Error("closed manager matched a domain")
	}

	if err := manager.Test(t.Context(), testCredentialName); failureCode(err) != codeClosed {
		t.Fatalf("closed Test() error = %v, want closed", err)
	}

	if err := manager.Replace(1, nil); failureCode(err) != codeClosed {
		t.Fatalf("closed Replace() error = %v, want closed", err)
	}
}

func newTestManager(t *testing.T, opts Options) *Manager {
	t.Helper()

	manager, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Error(err)
		}
	})

	return manager
}

func commandRule(
	t *testing.T,
	name string,
	domain string,
	header string,
	template string,
	revision string,
	ttl time.Duration,
	value string,
) Rule {
	t.Helper()

	source, err := NewCommandSource([]string{"/usr/bin/printf", value}, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}

	return Rule{
		Name: name, Domain: domain, Header: header, Template: template,
		Revision: revision, TTL: ttl, Source: source,
	}
}

func failedCommandSource(t *testing.T) Source {
	t.Helper()

	source, err := NewCommandSource([]string{"/bin/sh", "-c", "exit 1"}, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}

	return source
}

func failureCode(err error) string {
	failure, ok := errors.AsType[*Failure](err)
	if !ok {
		return ""
	}

	return failure.Code
}

func countLines(t *testing.T, path string) int {
	t.Helper()

	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}

	if err != nil {
		t.Fatal(err)
	}

	return strings.Count(string(data), "\n")
}

func waitForLineCount(t *testing.T, path string, want int) {
	t.Helper()

	deadline := time.Now().Add(2 * time.Second)

	for {
		if got := countLines(t, path); got >= want {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("line count for %s did not reach %d", path, want)
		}

		time.Sleep(10 * time.Millisecond)
	}
}
