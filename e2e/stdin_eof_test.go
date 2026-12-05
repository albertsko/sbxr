package e2e

import (
	"strings"
	"testing"
	"time"
)

func testDockerStdinEOF(t *testing.T) {
	t.Helper()

	const name = "sbxr-e2e-stdin"

	host := e2eSuite.primaryHost
	image := e2eSuite.images[busyboxRepository]
	e2eSuite.docker(t, host, "run", "--detach", "--name", name, image, "sleep", "300")
	t.Cleanup(func() { e2eSuite.dockerCleanup(t, host, "rm", "--force", name) })

	assertEOF := func(args ...string) {
		t.Helper()

		contextArgs := []string{"--context", "sbxr-" + host}

		result, err := e2eSuite.execute(
			t.Context(),
			15*time.Second,
			strings.NewReader("x"),
			"docker",
			append(contextArgs, args...)...)
		if err != nil || result.stdout != "x" {
			t.Fatalf("docker %v: stdout=%q, stderr=%q, err=%v", args, result.stdout, result.stderr, err)
		}
	}

	assertEOF("run", "-i", "--rm", image, "cat")
	assertEOF("exec", "-i", name, "cat")
}
