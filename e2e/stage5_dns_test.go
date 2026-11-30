package e2e

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/testnet"
)

func testStage5DNSRefresh(t *testing.T) {
	t.Helper()

	host := e2eSuite.primaryHost
	container := "sbxr-stage5-dns"
	e2eSuite.docker(t, host, "run", "-d", "--name", container, e2eSuite.images[busyboxRepository], "sleep", "300")
	t.Cleanup(func() { e2eSuite.dockerCleanup(t, host, "rm", "-f", container) })

	guestFile := func(path string) string {
		return e2eSuite.docker(t, host, "exec", container, "cat", path).stdout
	}

	const bootPath = "/proc/sys/kernel/random/boot_id"

	boot := guestFile(bootPath)
	resolv := guestFile("/etc/resolv.conf")

	checkAnswer := func(sequence int, want string) bool {
		name := fmt.Sprintf("refresh-%d.%s", sequence, testnet.Zone)

		out := e2eSuite.docker(t, host, "exec", container, "nslookup", "-type=A", name).stdout
		for line := range strings.SplitSeq(out, "\n") {
			if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "Address:" && fields[len(fields)-1] == want {
				return true
			}
		}

		return false
	}
	if !checkAnswer(0, e2eSuite.hostIP) {
		t.Fatal("guest did not receive the first authoritative server's answer")
	}

	const secondIP = "198.51.100.29"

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

	if err := writeAtomicTestFile(path, bytes.Replace(original, first, []byte(second), 1)); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(20 * time.Second)
	for sequence := 1; !checkAnswer(sequence, secondIP); sequence++ {
		if time.Now().After(deadline) {
			t.Fatal("guest continued using the old DNS override")
		}

		time.Sleep(250 * time.Millisecond)
	}

	if guestFile(bootPath) != boot || guestFile("/etc/resolv.conf") != resolv {
		t.Fatal("DNS refresh changed the guest boot or container resolver configuration")
	}
}
