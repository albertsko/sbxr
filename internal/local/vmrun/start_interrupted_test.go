package vmrun

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/albertsko/sbxr/internal/local/vmstore"
)

func TestStartPreservesStoppingHost(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "host.pid")
	t.Setenv("SBXR_TEST_STOPPING_HOST", marker)

	status, err := Start(t.Context(), vmstore.Store{}, "test", nil)
	if err == nil || !strings.Contains(err.Error(), "interrupted") || status.State != wantStopping {
		t.Fatalf("start returned status=%+v error=%v", status, err)
	}

	data, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}

	pid, err := strconv.Atoi(string(data))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("start killed stopping host: %v", err)
	}
}
