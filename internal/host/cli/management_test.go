package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/config"
)

const (
	vmName    = "demo"
	stateHome = "XDG_STATE_HOME"
)

func testStore(t *testing.T) config.Store {
	t.Helper()

	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(key, t.TempDir())
	}

	store, err := config.Open()
	if err != nil {
		t.Fatal(err)
	}

	return store
}

func install(t *testing.T, store config.Store, name string) {
	t.Helper()

	meta := config.Metadata{Name: name, Source: "image.tar", Digest: "sha256:abc", Env: []string{"TOKEN=private"}}
	if err := store.Create(meta, config.Defaults(false), nil); err != nil {
		t.Fatal(err)
	}
}

func invoke(t *testing.T, args string, want int) string {
	t.Helper()

	var out, diag bytes.Buffer

	code := Run(t.Context(), "dev", nil, strings.Fields(args), nil, &out, &diag)
	if code != want || code != 0 && (out.Len() != 0 || diag.Len() == 0) {
		t.Fatalf("%q: code %d, want %d, stdout %q, stderr %q", args, code, want, out.String(), diag.String())
	}

	return out.String()
}

func TestSelectionAndStatus(t *testing.T) {
	t.Setenv(stateHome, t.TempDir())

	store := testStore(t)
	if got := invoke(t, "ls --json", 0); got != "[]\n" {
		t.Fatalf("empty list: %q", got)
	}

	invoke(t, "status", 1)
	install(t, store, vmName)

	got := invoke(t, "status --json", 0)
	if !strings.Contains(got, `"state":"stopped"`) || strings.Contains(got, "TOKEN") {
		t.Fatalf("unexpected status: %s", got)
	}

	install(t, store, "other")
	invoke(t, "status", 1)
	invoke(t, "use demo", 0)
	invoke(t, "use missing", 1)
	invoke(t, "status other", 0)

	lock, err := store.Lock(vmName)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	if got := invoke(t, "ls", 0); !strings.Contains(got, "* demo") || !strings.Contains(got, "running") {
		t.Errorf("missing active default: %s", got)
	}

	if got := invoke(t, "status", 0); !strings.Contains(got, "State: running") {
		t.Errorf("expected running default: %s", got)
	}

	invoke(t, "config --cpu 3", 1)
}

func TestOfflineExportStatus(t *testing.T) {
	t.Setenv(stateHome, t.TempDir())

	store := testStore(t)
	install(t, store, vmName)

	lock, err := store.LockForExport(vmName)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	for _, args := range []string{"ls --json", "status --json"} {
		if got := invoke(t, args, 0); !strings.Contains(got, `"state":"stopped"`) {
			t.Errorf("%s during export: %s", args, got)
		}
	}
}

func TestSettings(t *testing.T) {
	t.Setenv(stateHome, t.TempDir())

	store := testStore(t)
	install(t, store, vmName)

	args := "config --json --cpu 4 --mem 1024M --docker=false --allow-domain z.net --allow-domain a.net -p 8080:80 --dns host --egress allowlist"
	got := invoke(t, args, 0)

	var result applied
	if err := json.Unmarshal([]byte(got), &result); err != nil {
		t.Fatal(err)
	}

	if result.CPU != 4 || result.Mem != "1GiB" || !slices.Equal(result.AllowedDomains, []string{"a.net", "z.net"}) ||
		result.DNS != "host" || result.Egress != "allowlist" || !strings.Contains(got, `"docker_host":null`) {
		t.Errorf("unexpected config: %s", got)
	}

	invoke(t, "config --clear-ports -p 81:81", 1)
	invoke(t, "config --apply --cpu 2", 1)
	invoke(t, "config --cpu 0", 1)
	got = invoke(t, "config --clear-ports --clear-allowed-domains --docker --json", 0)

	if !strings.Contains(got, `"publish":[]`) || !strings.Contains(got, `"allowed_domains":[]`) || !strings.Contains(got, `"docker_host":"unix:///`) {
		t.Errorf("unexpected config after clearing lists: %s", got)
	}

	text := invoke(t, "config", 0)

	desired := strings.Replace(text, "cpu: 4", "cpu: 3", 1)
	if err := os.WriteFile(store.Path(vmName), []byte(desired), 0o600); err != nil {
		t.Fatal(err)
	}

	invoke(t, "config --mem 2G", 1)

	if got := invoke(t, "config --json", 0); !strings.Contains(got, `"pending":true`) || !strings.Contains(got, `"cpu":4`) {
		t.Errorf("expected pending settings: %s", got)
	}

	if got := invoke(t, "config --apply", 0); got != desired {
		t.Errorf("config after apply: %s, want %s", got, desired)
	}
}

func TestConsole(t *testing.T) {
	t.Setenv(stateHome, t.TempDir())

	store := testStore(t)
	install(t, store, vmName)

	path := filepath.Join(store.Dir(vmName), "console.log")
	if err := os.WriteFile(path, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}

	if got := invoke(t, "logs", 0); got != "first" {
		t.Fatalf("logs: %q", got)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	r, w := io.Pipe()
	defer r.Close()

	done := make(chan int, 1)

	go func() {
		defer w.Close()

		done <- Run(ctx, "dev", nil, []string{"logs", "-f"}, nil, w, io.Discard)
	}()

	read := func(want string) {
		t.Helper()

		got := make([]byte, len(want))
		if _, err := io.ReadFull(r, got); err != nil || string(got) != want {
			t.Fatalf("logs: %q, want %q, err %v", got, want, err)
		}
	}
	read("first")

	if err := os.WriteFile(path, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}

	read("new")

	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte("new boot"), 0o600); err != nil {
		t.Fatal(err)
	}

	read("new boot")
	cancel()

	if code := <-done; code != 0 {
		t.Errorf("follow exit: %d", code)
	}
}
