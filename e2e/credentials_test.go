package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/testclient"
	"github.com/albertsko/sbxr/e2e/internal/testnet"
)

const (
	e2eCredentialName   = "e2e-token"
	e2eCredentialHeader = "Authorization"
)

func testCredentials(t *testing.T) {
	t.Helper()

	host := e2eSuite.primaryHost
	e2eSuite.docker(t, host, "pull", e2eSuite.images[clientRepository])

	sourcePath := filepath.Join(e2eSuite.root, "credential-source")
	firstSecret := randomCredentialSecret(t)
	secondSecret := randomCredentialSecret(t)
	writeCredentialSource(t, sourcePath, firstSecret)

	e2eSuite.testNetwork.ExpectHTTPSCredential(
		e2eCredentialHeader,
		"Bearer "+firstSecret,
	)
	t.Cleanup(func() {
		e2eSuite.testNetwork.ExpectHTTPSCredential("", "")
		removeCredentialCleanup(t, host)
	})

	addCredential(t, host, sourcePath, "5s")

	listResult := e2eSuite.cli(t, "cred", "list", "--host", host, "--json")
	requireJSON(t, listResult.stdout)
	requireNoSensitiveBytes(t, "credential list", []byte(listResult.stdout), firstSecret, secondSecret)

	testResult := e2eSuite.cli(t, "cred", "test", e2eCredentialName, "--host", host, "--json")
	requireJSON(t, testResult.stdout)
	requireNoSensitiveBytes(t, "credential test", []byte(testResult.stdout), firstSecret, secondSecret)

	t.Run("h1_injection", func(t *testing.T) {
		assertCredentialRequest(t, host, testclient.ModeHTTPS, "HTTP/1.1")
	})
	t.Run("h2_injection", func(t *testing.T) {
		assertCredentialRequest(t, host, testclient.ModeHTTPSH2, "HTTP/2.0")
	})
	t.Run("non_root_injection", func(t *testing.T) {
		// A non-root client must trust the host VM CA through the injected bundle.
		e2eSuite.testNetwork.ClearHTTPSRequests()

		invocation := credentialClientInvocation(t, testclient.ModeHTTPS, liveName, "")
		invocation.user = nonRootUser

		result := runClient(t, host, invocation)
		if result.Status != 200 {
			t.Fatalf("non-root credential request status = %d, want 200", result.Status)
		}

		if observation := credentialObservation(t); !observation.CredentialMatches {
			t.Fatalf("non-root upstream credential observation: %+v", observation)
		}
	})
	t.Run("redirect_not_followed", func(t *testing.T) {
		e2eSuite.testNetwork.ClearHTTPSRequests()

		result := runCredentialClient(t, host, testclient.ModeHTTPS, liveName, "/redirect")
		if result.Status != 302 {
			t.Fatalf("credential redirect status = %d, want 302", result.Status)
		}

		observation := credentialObservation(t)
		if !observation.CredentialMatches {
			t.Fatalf("redirect origin credential observation: %+v", observation)
		}

		requireNoCredentialObservation(t)
	})
	t.Run("invalid_authorities", func(t *testing.T) {
		testInvalidCredentialAuthorities(t, host)
	})
	t.Run("cache_and_test_bypass", func(t *testing.T) {
		removeCredential(t, host)
		addCredential(t, host, sourcePath, "5s")
		assertCredentialRequest(t, host, testclient.ModeHTTPS, "HTTP/1.1")

		writeCredentialSource(t, sourcePath, secondSecret)
		e2eSuite.cli(t, "cred", "test", e2eCredentialName, "--host", host, "--json")

		e2eSuite.testNetwork.ClearHTTPSRequests()

		result := runCredentialClient(t, host, testclient.ModeHTTPS, liveName, "")
		if result.Status != 200 {
			t.Fatalf("cached credential request status = %d, want 200", result.Status)
		}

		if observation := credentialObservation(t); !observation.CredentialMatches {
			t.Fatal("credential cache did not retain the first value before TTL expiry")
		}

		e2eSuite.testNetwork.ExpectHTTPSCredential(
			e2eCredentialHeader,
			"Bearer "+secondSecret,
		)
		waitForCredentialRefresh(t, host)
	})
	t.Run("live_remove_and_add", func(t *testing.T) {
		removeCredential(t, host)
		e2eSuite.testNetwork.ClearHTTPSRequests()

		result := runClient(t, host, clientInvocation{
			mode:    testclient.ModeHTTPS,
			address: fixtureAddress(t, e2eSuite.testNetwork.Addresses.HTTPS, liveName),
			name:    liveName,
			host:    liveName,
		})
		if result.Status != 200 {
			t.Fatalf("request after credential removal status = %d, want 200", result.Status)
		}

		if observation := credentialObservation(t); observation.CredentialPresent {
			t.Fatal("removed credential was still injected")
		}

		addCredential(t, host, sourcePath, "0")
		assertCredentialRequest(t, host, testclient.ModeHTTPS, "HTTP/1.1")
	})
	t.Run("host_restart", func(t *testing.T) {
		result := e2eSuite.cli(t, "host", "stop", host, "--json")
		requireJSON(t, result.stdout)
		result = e2eSuite.cli(t, "host", "start", host, "--json")
		requireJSON(t, result.stdout)

		assertCredentialRequest(t, host, testclient.ModeHTTPSH2, "HTTP/2.0")
	})
	t.Run("source_failure", func(t *testing.T) {
		if err := os.Remove(sourcePath); err != nil {
			t.Fatal(err)
		}

		credentialTest := e2eSuite.runFailure(
			t,
			e2eSuite.binary,
			"cred",
			"test",
			e2eCredentialName,
			"--host",
			host,
			"--json",
		)
		requireNoSensitiveBytes(
			t,
			"failed credential test",
			[]byte(credentialTest.stdout+credentialTest.stderr),
			firstSecret,
			secondSecret,
		)

		e2eSuite.testNetwork.ClearHTTPSRequests()

		result := runCredentialClient(t, host, testclient.ModeHTTPS, liveName, "")
		if result.Status != 403 {
			t.Fatalf("source failure status = %d, want 403", result.Status)
		}

		requireNoCredentialObservation(t)
		requireDenied(t, host, "source_failure", "sni")

		allowLast := e2eSuite.runFailure(
			t,
			e2eSuite.binary,
			"egress",
			"allow",
			"--last",
			"--host",
			host,
			"--json",
		)
		requireNoSensitiveBytes(
			t,
			"credential allow-last denial",
			[]byte(allowLast.stdout+allowLast.stderr),
			firstSecret,
			secondSecret,
		)
	})

	scanCredentialSurfaces(t, host, firstSecret, secondSecret)
}

func testInvalidCredentialAuthorities(t *testing.T, host string) {
	t.Helper()

	tests := []struct {
		name       string
		mode       string
		authority  string
		wantStatus int
	}{
		{
			name:       "h1_mismatch",
			mode:       testclient.ModeHTTPS,
			authority:  "mismatch.e2e.sbxr.test",
			wantStatus: 403,
		},
		{
			name:       "h1_duplicate",
			mode:       testclient.ModeHTTPSDuplicateHost,
			authority:  liveName,
			wantStatus: 403,
		},
		{
			name:       "h2_mismatch",
			mode:       testclient.ModeHTTPSH2AuthorityMismatch,
			authority:  "mismatch.e2e.sbxr.test",
			wantStatus: 0,
		},
		{
			name:       "h2_duplicate_authority",
			mode:       testclient.ModeHTTPSH2DuplicateAuthority,
			authority:  liveName,
			wantStatus: 0,
		},
		{
			name:       "h2_regular_host",
			mode:       testclient.ModeHTTPSH2RegularHost,
			authority:  liveName,
			wantStatus: 0,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			e2eSuite.testNetwork.ClearHTTPSRequests()

			result := runCredentialClient(t, host, test.mode, test.authority, "")
			if result.Status != test.wantStatus {
				t.Fatalf("invalid authority status = %d, want %d", result.Status, test.wantStatus)
			}

			requireNoCredentialObservation(t)
		})
	}
}

func addCredential(t *testing.T, host, sourcePath, ttl string) {
	t.Helper()

	result := e2eSuite.cli(
		t,
		"cred",
		"add",
		e2eCredentialName,
		"--host",
		host,
		"--domain",
		liveName,
		"--header",
		e2eCredentialHeader,
		"--template",
		"Bearer {secret}",
		"--file",
		sourcePath,
		"--ttl",
		ttl,
		"--json",
	)
	requireJSON(t, result.stdout)
}

func removeCredential(t *testing.T, host string) {
	t.Helper()

	result := e2eSuite.cli(
		t,
		"cred",
		"remove",
		e2eCredentialName,
		"--host",
		host,
		"--json",
	)
	requireJSON(t, result.stdout)
}

func removeCredentialCleanup(t *testing.T, host string) {
	t.Helper()

	_, _ = e2eSuite.execute(
		context.Background(),
		cleanupTimeout,
		nil,
		e2eSuite.binary,
		"cred",
		"remove",
		e2eCredentialName,
		"--host",
		host,
		"--json",
	)
}

func assertCredentialRequest(t *testing.T, host, mode, protocol string) {
	t.Helper()

	e2eSuite.testNetwork.ClearHTTPSRequests()

	result := runCredentialClient(t, host, mode, liveName, "")
	if result.Status != 200 {
		t.Fatalf("credential request status = %d, want 200", result.Status)
	}

	if result.Protocol != protocol {
		t.Fatalf("credential request protocol = %q, want %q", result.Protocol, protocol)
	}

	observation := credentialObservation(t)
	if !observation.CredentialMatches {
		t.Fatalf("upstream credential observation: %+v", observation)
	}
}

func runCredentialClient(
	t *testing.T,
	host, mode, authority, path string,
) testclient.Result {
	t.Helper()

	return runClient(t, host, credentialClientInvocation(t, mode, authority, path))
}

func credentialClientInvocation(t *testing.T, mode, authority, path string) clientInvocation {
	t.Helper()

	return clientInvocation{
		mode:    mode,
		address: fixtureAddress(t, e2eSuite.testNetwork.Addresses.HTTPS, liveName),
		name:    liveName,
		host:    authority,
		path:    path,
		clientArgs: []string{
			"-ca",
			"",
		},
	}
}

func credentialObservation(t *testing.T) testnet.HTTPSObservation {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()

	observation, err := e2eSuite.testNetwork.WaitForHTTPSObservation(ctx)
	if err != nil {
		t.Fatal(err)
	}

	return observation
}

func requireNoCredentialObservation(t *testing.T) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()

	if observation, err := e2eSuite.testNetwork.WaitForHTTPSObservation(ctx); err == nil {
		t.Fatalf("rejected request reached upstream: %+v", observation)
	} else if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func waitForCredentialRefresh(t *testing.T, host string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()

	for {
		if ctx.Err() != nil {
			t.Fatal("credential cache did not refresh after TTL expiry")
		}

		e2eSuite.testNetwork.ClearHTTPSRequests()

		result := runCredentialClient(t, host, testclient.ModeHTTPS, liveName, "")
		if result.Status != 200 {
			t.Fatalf("credential refresh status = %d, want 200", result.Status)
		}

		if observation := credentialObservation(t); observation.CredentialMatches {
			return
		}

		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			t.Fatal("credential cache did not refresh after TTL expiry")
		case <-timer.C:
		}
	}
}

func randomCredentialSecret(t *testing.T) string {
	t.Helper()

	value := make([]byte, 16)
	if _, err := rand.Read(value); err != nil {
		t.Fatal(err)
	}

	return "sbxr-e2e-" + hex.EncodeToString(value)
}

func writeCredentialSource(t *testing.T, path, value string) {
	t.Helper()

	if err := os.WriteFile(path, []byte(value+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func scanCredentialSurfaces(t *testing.T, host string, secrets ...string) {
	t.Helper()

	const containerName = "sbxr-e2e-secret-scan"

	e2eSuite.docker(
		t,
		host,
		"create",
		"--name",
		containerName,
		e2eSuite.images[busyboxRepository],
		"sleep",
		"60",
	)
	t.Cleanup(func() {
		e2eSuite.dockerCleanup(t, host, "rm", "--force", containerName)
	})

	inspect := e2eSuite.docker(t, host, "inspect", containerName)
	caPEM := e2eSuite.docker(t, host, "cp", containerName+":/run/sbxr/ca.pem", "-")
	bundlePEM := e2eSuite.docker(t, host, "cp", containerName+":/run/sbxr/ca-bundle.pem", "-")
	surfaces := make([][]byte, 0, 6)
	surfaces = append(surfaces,
		[]byte(inspect.stdout+inspect.stderr),
		[]byte(caPEM.stdout+caPEM.stderr),
		[]byte(bundlePEM.stdout+bundlePEM.stderr),
		e2eSuite.commandLog(),
	)

	stateHome := environmentValue(e2eSuite.env, "XDG_STATE_HOME")

	privateKeys := readScanFiles(
		t,
		filepath.Join(stateHome, "sbxr", "hosts", host, "ca", "private"),
		".key",
	)
	if len(privateKeys) == 0 {
		t.Fatal("private CA scan found no key bytes")
	}

	sensitive := make([]string, 0, len(privateKeys)+len(secrets))
	sensitive = append(sensitive, secrets...)

	for _, key := range privateKeys {
		sensitive = append(sensitive, string(key))
	}

	for _, path := range []string{
		filepath.Join(stateHome, "sbxr", "audit"),
		filepath.Join(stateHome, "sbxr", "daemon.log"),
	} {
		surfaces = append(surfaces, readScanFiles(t, path, "")...)
	}

	for index, surface := range surfaces {
		requireNoSensitiveBytes(
			t,
			fmt.Sprintf("credential surface %d", index),
			surface,
			sensitive...,
		)
	}
}

func readScanFiles(t *testing.T, path, suffix string) [][]byte {
	t.Helper()

	var contents [][]byte

	err := filepath.WalkDir(path, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}

			return walkErr
		}

		if entry.IsDir() {
			return nil
		}

		if suffix != "" && !strings.HasSuffix(entry.Name(), suffix) {
			return nil
		}

		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("inspect scan file %s: %w", current, err)
		}

		if !info.Mode().IsRegular() || info.Size() > 16<<20 {
			return nil
		}

		content, err := os.ReadFile(current)
		if err != nil {
			return fmt.Errorf("read scan file %s: %w", current, err)
		}

		contents = append(contents, content)

		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("scan %s: %v", path, err)
	}

	return contents
}

func requireNoSensitiveBytes(
	t *testing.T,
	name string,
	content []byte,
	secrets ...string,
) {
	t.Helper()

	for _, secret := range secrets {
		if secret != "" && bytes.Contains(content, []byte(secret)) {
			t.Fatalf("%s contains a test credential value", name)
		}
	}

	for _, marker := range []string{
		"-----BEGIN PRIVATE KEY-----",
		"-----BEGIN EC PRIVATE KEY-----",
		"-----BEGIN RSA PRIVATE KEY-----",
	} {
		if bytes.Contains(content, []byte(marker)) {
			t.Fatalf("%s contains private key bytes", name)
		}
	}
}
