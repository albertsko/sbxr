package vmrun

import (
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	testHostRole = "__vm-host"
	wantStopping = "stopping"
)

func TestTestBinaryRejectsVMChildRole(t *testing.T) {
	t.Parallel()

	for _, role := range []string{"__vm", testHostRole} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()

			child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$", role, "normal")
			if err := child.Run(); err == nil {
				t.Fatal("test binary accepted a production child role")
			}
		})
	}
}

//nolint:forbidigo // TestMain must terminate child roles before the test runner can recurse.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == testHostRole && os.Getenv("SBXR_TEST_STOPPING_HOST") != "" {
		if err := os.WriteFile(
			os.Getenv("SBXR_TEST_STOPPING_HOST"),
			[]byte(strconv.Itoa(os.Getpid())),
			0o600,
		); err != nil {
			os.Exit(3)
		}

		if os.Getenv("SBXR_TEST_HOST_DIAGNOSTIC") == "1" {
			_, _ = os.Stderr.WriteString("test host startup diagnostic\n")
		}

		ready := os.NewFile(3, "startup result")
		if err := guestapi.WriteFrame(
			ready,
			startup{Status: proto.Status{State: wantStopping}, Error: "VM start interrupted by stop"},
		); err != nil {
			os.Exit(3)
		}

		_ = ready.Close()

		time.Sleep(10 * time.Second)
		os.Exit(0)
	}

	for _, arg := range os.Args[1:] {
		if arg == "__vm" || arg == testHostRole {
			os.Exit(2) // Production child roles must never re-run the test suite.
		}
	}

	os.Exit(m.Run())
}
