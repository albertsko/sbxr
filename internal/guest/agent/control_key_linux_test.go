package agent

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
	"golang.org/x/sys/unix"
)

func TestLegacyBindControlResult(t *testing.T) {
	t.Parallel()

	config := DefaultConfig()
	config.BootIDPath = filepath.Join(t.TempDir(), "boot-id")

	if err := os.WriteFile(config.BootIDPath, []byte("test-boot\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	params, err := json.Marshal(guestapi.BindControlRequest{BootID: "test-boot", Token: strings.Repeat("ab", 32)})
	if err != nil {
		t.Fatal(err)
	}

	conn := &vsockConn{remote: vsockAddr{CID: unix.VMADDR_CID_HOST}}

	resp := New(config).bindControl(conn, guestapi.Request{ID: 1, Method: guestapi.MethodBindControl, Params: params})
	if resp.Error != nil {
		t.Fatal("guest rejected legacy bind")
	}

	var legacy struct {
		Bound bool `json:"bound"`
	}
	if err := json.Unmarshal(resp.Result, &legacy, json.RejectUnknownMembers(true)); err != nil || !legacy.Bound {
		t.Fatal("legacy decoder did not receive a bound-only reply")
	}
}
