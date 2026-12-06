package guestdist

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
)

const (
	testAMD64   = "amd64"
	testARM64   = "arm64"
	testNotices = "THIRD-PARTY.md"
	interrupted = "interrupted"
)

func testStore(t *testing.T) (*Store, *httptest.Server, *atomic.Int64) {
	t.Helper()

	handler := registry.New()
	gets := new(atomic.Int64)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/blobs/") {
			gets.Add(1)
		}

		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	store := NewStore(t.TempDir(), t.TempDir())
	store.client = client{
		repo:      strings.TrimPrefix(server.URL, "http://") + "/guest",
		transport: server.Client().Transport,
	}

	return store, server, gets
}

func publishGuest(t *testing.T, store *Store, version string) Ref {
	t.Helper()
	images, out := fixtures(t, version)

	digest, err := Pack(t.Context(), version, images, out)
	if err != nil {
		t.Fatal(err)
	}

	if err := store.client.push(t.Context(), out, UpgradeTag, authn.NewMultiKeychain()); err != nil {
		t.Fatal(err)
	}

	return Ref{Version: version, Compatibility: Compatibility, Digest: digest}
}

func TestEnsureVerifiedOffline(t *testing.T) {
	t.Parallel()
	store, server, gets := testStore(t)
	ref := publishGuest(t, store, "v1.9.9")
	before := gets.Load()

	payload, err := store.Ensure(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	// One config and exactly two payload requests.
	if got := gets.Load() - before; got != 3 {
		t.Fatalf("cold GETs = %d, want config plus two payloads", got)
	}

	server.Close()

	again, err := store.Ensure(t.Context(), ref)
	if err != nil || again != payload {
		t.Fatalf("offline ensure = %+v, %v", again, err)
	}

	for path, want := range map[string]string{
		payload.Kernel: "v1.9.9:" + runtime.GOARCH + ":kernel",
		payload.Root:   "v1.9.9:" + runtime.GOARCH + ":root.ext4",
	} {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != want {
			t.Fatalf("payload = %q, %v", got, err)
		}
	}

	if err := os.WriteFile(payload.Root, []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := store.Ensure(t.Context(), ref); err == nil {
		t.Fatal("damaged cache accepted offline")
	}

	if err := os.WriteFile(
		payload.Kernel,
		bytes.Repeat([]byte("x"), len("v1.9.9:"+runtime.GOARCH+":kernel")),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	if err := verifyFile(t.Context(), payload.Kernel, v1.Descriptor{
		Annotations: map[string]string{
			rawSize: fmt.Sprint(len("v1.9.9:" + runtime.GOARCH + ":kernel")),
			rawSHA:  "sha256:" + filepath.Base(payload.Kernel),
		},
	}); err == nil {
		t.Fatal("same-size corrupt kernel accepted")
	}
}

func TestEnsureRejectsDamagedPayload(t *testing.T) {
	t.Parallel()

	var compressed bytes.Buffer

	z := gzip.NewWriter(&compressed)
	_, _ = z.Write([]byte("root"))
	_ = z.Close()
	good := compressed.Bytes()

	cases := []string{
		"short", "long", "compressed hash", "decoded size", "decoded hash", interrupted, "overflow", "second member",
	}
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			data := bytes.Clone(good)
			desc := v1.Descriptor{
				MediaType: rootType,
				Size:      int64(len(data)),
				Digest:    v1.Hash{Algorithm: "sha256", Hex: fmt.Sprintf("%x", sha256.Sum256(data))},
				Annotations: map[string]string{
					rawSize: "4",
					rawSHA:  fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("root"))),
				},
			}

			switch name {
			case "short":
				data = data[:len(data)-1]
			case "long":
				data = append(data, 0)
			case "second member":
				data = append(data, good...)
				desc.Size = int64(len(data))
				desc.Digest.Hex = fmt.Sprintf("%x", sha256.Sum256(data))
			case "compressed hash":
				desc.Digest.Hex = strings.Repeat("0", 64)
			case "decoded size":
				desc.Annotations[rawSize] = "3"
			case "decoded hash":
				desc.Annotations[rawSHA] = "sha256:" + strings.Repeat("0", 64)
			case "overflow":
				desc.Annotations[rawSize] = "9223372036854775807"
			case interrupted:
			}

			ctx := t.Context()
			if name == interrupted {
				canceled, cancel := context.WithCancel(ctx)
				cancel()

				ctx = canceled
			}

			path := filepath.Join(t.TempDir(), "blob")
			if err := installBlob(ctx, path, io.NopCloser(bytes.NewReader(data)), desc); err == nil {
				t.Fatal("damaged payload accepted")
			}

			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("partial blob exists: %v", err)
			}
		})
	}
}

func TestUpgradeMonotonic(t *testing.T) {
	t.Parallel()
	store, server, _ := testStore(t)
	builtin := publishGuest(t, store, "v1.9.9")
	newer := publishGuest(t, store, "v1.10.0")

	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			ref, _, err := store.Upgrade(t.Context(), builtin)
			if err != nil || ref != newer {
				t.Errorf("upgrade = %+v, %v", ref, err)
			}
		})
	}

	wg.Wait()

	if ref, changed, err := store.Upgrade(t.Context(), builtin); err != nil || changed || ref != newer {
		t.Fatalf("equal upgrade = %+v, %v, %v", ref, changed, err)
	}

	publishGuest(t, store, "v1.10.0-rc.1")

	if ref, changed, err := store.Upgrade(t.Context(), builtin); err != nil || changed || ref != newer {
		t.Fatalf("prerelease downgrade = %+v, %v, %v", ref, changed, err)
	}

	server.Close()

	if ref, err := store.Current(builtin); err != nil || ref != newer {
		t.Fatalf("offline current = %+v, %v", ref, err)
	}

	if err := os.RemoveAll(store.Cache); err != nil {
		t.Fatal(err)
	}

	if ref, err := store.Current(builtin); err != nil || ref != newer {
		t.Fatalf("cache eviction lost selection = %+v, %v", ref, err)
	}

	if _, err := store.Ensure(t.Context(), newer); err == nil {
		t.Fatal("missing bytes accepted offline")
	}

	if err := os.WriteFile(filepath.Join(store.State, "guest-selection.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := store.Current(builtin); err == nil || !strings.Contains(err.Error(), "remove") {
		t.Fatalf("malformed selection lacks recovery: %v", err)
	}
}

func TestEnsureReusesKernelAndRecoversEvictedSelection(t *testing.T) {
	t.Parallel()
	store, _, gets := testStore(t)

	builtin := publishGuest(t, store, "v1.9.9")
	if _, err := store.Ensure(t.Context(), builtin); err != nil {
		t.Fatal(err)
	}

	images, out := fixtures(t, "v1.10.0")
	for _, arch := range []string{testAMD64, testARM64} {
		dir := filepath.Join(images, "linux-"+arch)

		kernel := []byte("v1.9.9:" + arch + ":kernel")
		if err := os.WriteFile(filepath.Join(dir, kernelFile), kernel, 0o600); err != nil {
			t.Fatal(err)
		}

		var sums strings.Builder

		for _, name := range []string{kernelFile, rootFile, testNotices} {
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}

			fmt.Fprintf(&sums, "%x  ./%s\n", sha256.Sum256(data), name)
		}

		if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	digest, err := Pack(t.Context(), "v1.10.0", images, out)
	if err != nil {
		t.Fatal(err)
	}

	if err := store.client.push(t.Context(), out, UpgradeTag, authn.NewMultiKeychain()); err != nil {
		t.Fatal(err)
	}

	ref := Ref{Version: "v1.10.0", Compatibility: 1, Digest: digest}
	before := gets.Load()

	if _, err := store.Ensure(t.Context(), ref); err != nil {
		t.Fatal(err)
	}

	if got := gets.Load() - before; got != 2 {
		t.Fatalf("shared kernel fetched again: %d GETs, want config plus root", got)
	}

	if _, _, err := store.Upgrade(t.Context(), builtin); err != nil {
		t.Fatal(err)
	}

	if err := os.RemoveAll(store.Cache); err != nil {
		t.Fatal(err)
	}

	selected, err := store.Current(builtin)
	if err != nil || selected != ref {
		t.Fatalf("evicted selection = %+v, %v", selected, err)
	}

	if _, err := store.Ensure(t.Context(), selected); err != nil {
		t.Fatalf("online recovery: %v", err)
	}
}

func TestUpgradeRejectsWrongIdentityAndPreservesSelection(t *testing.T) {
	t.Parallel()
	store, _, _ := testStore(t)
	builtin := publishGuest(t, store, "v1.9.9")

	ref := publishGuest(t, store, "v1.10.0")
	if _, _, err := store.Upgrade(t.Context(), builtin); err != nil {
		t.Fatal(err)
	}

	wrong := ref

	wrong.Version = "v99.0.0"
	if _, err := store.Ensure(t.Context(), wrong); err == nil {
		t.Fatal("wrong identity accepted")
	}

	path := filepath.Join(store.State, "guest-selection.json")

	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	publishGuest(t, store, "v1.11.0")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, _, err := store.Upgrade(ctx, builtin); err == nil {
		t.Fatal("canceled upgrade succeeded")
	}

	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("canceled upgrade changed selection: %v", err)
	}

	lock, err := store.lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if _, err := store.Ensure(ctx, ref); !errors.Is(err, context.Canceled) {
		t.Fatalf("lock cancellation = %v", err)
	}

	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := store.Ensure(t.Context(), ref); err != nil {
		t.Fatalf("lock not released: %v", err)
	}

	for _, name := range []string{"index", runtime.GOARCH, runtime.GOARCH + "-config"} {
		path := filepath.Join(store.metadataDir(ref.Digest), name)

		good, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}

		if _, err := store.cached(ref); err == nil {
			t.Fatalf("tampered %s accepted", name)
		}

		if got, err := store.Current(builtin); err != nil || got != ref {
			t.Fatalf("cache damage changed ordering: %+v, %v", got, err)
		}

		if err := os.WriteFile(path, good, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	wrong = ref
	wrong.Compatibility = 2

	data, _ := json.Marshal(wrong)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := store.Current(builtin); err == nil {
		t.Fatal("unauthenticated compatibility accepted")
	}

	indexData, err := os.ReadFile(store.selectionIndex(ref.Digest))
	if err != nil {
		t.Fatal(err)
	}

	var index v1.IndexManifest
	if err := json.Unmarshal(indexData, &index); err != nil {
		t.Fatal(err)
	}

	index.Annotations[compatKey] = "2"
	indexData, _ = json.Marshal(index)

	wrong.Digest = fmt.Sprintf("sha256:%x", sha256.Sum256(indexData))
	if err := os.WriteFile(store.selectionIndex(wrong.Digest), indexData, 0o600); err != nil {
		t.Fatal(err)
	}

	data, _ = json.Marshal(wrong)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	if got, err := store.Current(builtin); err != nil || got != builtin {
		t.Fatalf("authenticated incompatible selection = %+v, %v", got, err)
	}
}

func TestUpgradeAuthenticatesEvictedSelectionBeforeOrdering(t *testing.T) {
	t.Parallel()
	store, _, _ := testStore(t)
	builtin := publishGuest(t, store, "v1.9.9")

	selected := publishGuest(t, store, "v1.12.0")
	if _, _, err := store.Upgrade(t.Context(), builtin); err != nil {
		t.Fatal(err)
	}

	publishGuest(t, store, "v1.10.0")

	if err := os.RemoveAll(store.Cache); err != nil {
		t.Fatal(err)
	}

	selected.Version = "v1.0.0" // A valid JSON state file is not authority for release ordering.
	data, _ := json.Marshal(selected)

	path := filepath.Join(store.State, "guest-selection.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, _, err := store.Upgrade(t.Context(), builtin); err == nil {
		t.Fatal("unverified state version permitted a downgrade")
	}

	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, after) {
		t.Fatalf("rejected upgrade changed state: %v", err)
	}
}

func TestUpgradeRacingTagResolutions(t *testing.T) {
	t.Parallel()

	handler := registry.New()

	var pause atomic.Bool

	resolved := make(chan struct{})
	resume := make(chan struct{})

	release := sync.OnceFunc(func() { close(resume) })
	defer release()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/manifests/"+UpgradeTag) ||
			!pause.CompareAndSwap(true, false) {
			handler.ServeHTTP(w, r)
			return
		}

		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, r)
		close(resolved)

		select {
		case <-resume:
		case <-r.Context().Done():
			return
		}

		maps.Copy(w.Header(), recorder.Header())

		w.WriteHeader(recorder.Code)
		_, _ = w.Write(recorder.Body.Bytes())
	}))
	t.Cleanup(server.Close)
	store := NewStore(t.TempDir(), t.TempDir())
	store.client = client{
		repo: strings.TrimPrefix(server.URL, "http://") + "/guest", transport: server.Client().Transport,
	}
	builtin := publishGuest(t, store, "v1.0.0")
	publishGuest(t, store, "v1.9.9")
	pause.Store(true)

	var wg sync.WaitGroup
	wg.Go(func() {
		ref, changed, err := store.Upgrade(t.Context(), builtin)
		if err != nil || changed || ref.Version != "v1.10.0" {
			t.Errorf("late old resolution = %+v, %v, %v", ref, changed, err)
		}
	})
	<-resolved

	newer := publishGuest(t, store, "v1.10.0")
	if got, changed, err := store.Upgrade(t.Context(), builtin); err != nil || !changed || got != newer {
		t.Errorf("new resolution = %+v, %v, %v", got, changed, err)
	}

	release()
	wg.Wait()

	if got, err := store.Current(builtin); err != nil || got != newer {
		t.Fatalf("racing upgrades downgraded: %+v, %v", got, err)
	}
}

func TestEnsureConcurrentAndNewerBuiltinOffline(t *testing.T) {
	t.Parallel()
	store, server, _ := testStore(t)
	old := publishGuest(t, store, "v1.9.9")
	ref := publishGuest(t, store, "v1.10.0")

	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			other := NewStore(store.Cache, store.State)

			other.client = store.client
			if _, err := other.Ensure(t.Context(), ref); err != nil {
				t.Error(err)
			}
		})
	}

	wg.Wait()

	if _, _, err := store.Upgrade(t.Context(), old); err != nil {
		t.Fatal(err)
	}

	newer := publishGuest(t, store, "v1.11.0")

	server.Close()

	if got, err := store.Current(newer); err != nil || got != newer {
		t.Fatalf("newer builtin not chosen: %+v, %v", got, err)
	}

	if _, err := store.Ensure(t.Context(), newer); err == nil || !strings.Contains(err.Error(), "network required") {
		t.Fatalf("uncached newer builtin should fail clearly offline: %v", err)
	}
}

func TestEnsureInterruptedAtomicWrite(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "blob")

	err := atomicFile(path, func(file *os.File) error {
		if _, err := file.WriteString("partial"); err != nil {
			return fmt.Errorf("write partial fixture: %w", err)
		}

		return context.Canceled
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("write cancellation = %v", err)
	}

	files, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(files) != 0 {
		t.Fatalf("partial files remain: %v, %v", files, err)
	}
}

func TestCurrentAuthenticatesOrderingAfterEviction(t *testing.T) {
	t.Parallel()

	for _, damage := range []bool{false, true} {
		t.Run(fmt.Sprint(damage), func(t *testing.T) {
			t.Parallel()
			store, _, _ := testStore(t)
			builtin := publishGuest(t, store, "v1.9.9")

			selected := publishGuest(t, store, "v1.12.0")
			if _, _, err := store.Upgrade(t.Context(), builtin); err != nil {
				t.Fatal(err)
			}

			if err := os.RemoveAll(store.Cache); err != nil {
				t.Fatal(err)
			}

			if damage {
				wrong := selected
				wrong.Version = "v1.0.0"

				data, _ := json.Marshal(wrong)
				if err := os.WriteFile(filepath.Join(store.State, "guest-selection.json"), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}

			current, err := store.Current(builtin)
			if damage && err != nil {
				return
			}

			if err != nil || current != selected {
				t.Fatalf("eviction changed winner: %+v, %v", current, err)
			}

			if _, err := store.Ensure(t.Context(), current); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestUpgradeDoesNotFetchOldPayload(t *testing.T) {
	t.Parallel()

	handler := registry.New()

	var denied atomic.Value
	denied.Store("")

	var requests atomic.Int64

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == denied.Load().(string) {
			requests.Add(1)
			http.Error(w, "old root unavailable", http.StatusNotFound)

			return
		}

		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	store := NewStore(t.TempDir(), t.TempDir())
	store.client = client{
		repo: strings.TrimPrefix(server.URL, "http://") + "/guest", transport: server.Client().Transport,
	}
	builtin := publishGuest(t, store, "v1.0.0")

	old := publishGuest(t, store, "v1.9.9")
	if _, _, err := store.Upgrade(t.Context(), builtin); err != nil {
		t.Fatal(err)
	}

	a, err := store.cached(old)
	if err != nil {
		t.Fatal(err)
	}

	denied.Store("/v2/guest/blobs/" + a.manifest.Layers[1].Digest.String())

	newer := publishGuest(t, store, "v1.10.0")
	if err := os.RemoveAll(filepath.Join(store.Cache, "guest", "blobs")); err != nil {
		t.Fatal(err)
	}

	got, changed, err := store.Upgrade(t.Context(), builtin)
	if err != nil || !changed || got != newer || requests.Load() != 0 {
		t.Fatalf("upgrade fetched old payload: %+v, %v, %v, requests=%d", got, changed, err, requests.Load())
	}
}
