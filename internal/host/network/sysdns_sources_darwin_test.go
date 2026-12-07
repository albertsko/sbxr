package network

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

func TestDarwinMalformedResolverSource(t *testing.T) {
	t.Parallel()

	for _, directive := range []string{"port", "nameserver", "domain", "search_order", "serverless"} {
		t.Run(directive, func(t *testing.T) {
			t.Parallel()

			text := "nameserver 127.0.0.1\n" + directive + " # missing operand\n"
			if directive == "serverless" {
				text = "options timeout:1\n"
			}

			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "malformed.example"), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}

			if scopes, err := readResolverFiles(dir); err == nil {
				t.Fatalf("malformed resolver succeeded: %+v", scopes)
			}
		})
	}
}

func TestDarwinServerlessDictionary(t *testing.T) {
	t.Parallel()

	api, err := openNativeAPI()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := api.close(); err != nil {
			t.Error(err)
		}
	})
	dict := nativeDictionary(t, api, `<key>SupplementalMatchDomains</key><array><string>corp.example</string></array>`)

	scopes, err := api.scopesFromDictionary(dict)
	if err != nil {
		t.Fatal(err)
	}

	if len(scopes) != 0 {
		t.Fatalf("serverless dictionary shadows default: %+v", scopes)
	}
}

func TestDarwinResolverFilenameNormalization(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "CORP.EXAMPLE."), []byte("nameserver 127.0.0.1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	scopes, err := readResolverFiles(dir)
	if err != nil {
		t.Fatal(err)
	}

	if len(scopes) != 1 || scopes[0].Domains[0] != darwinDomain {
		t.Fatalf("filename domains = %+v", scopes)
	}
}

func TestDarwinResolverFIFO(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	path := filepath.Join(dir, "fifo.example")
	if err := unix.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)

	go func() { _, err := readResolverFiles(dir); done <- err }()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("FIFO accepted as resolver source")
		}
	case <-time.After(500 * time.Millisecond):
		// Release the baseline's blocked reader before reporting the behavioral failure.
		fd, err := unix.Open(path, unix.O_WRONLY|unix.O_NONBLOCK, 0)
		if err != nil {
			t.Fatal(err)
		}

		_ = unix.Close(fd)

		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("FIFO reader failed to clean up")
		}

		t.Fatal("resolver discovery blocked on FIFO")
	}
}

func TestDarwinSearchOnlyServiceSkipsInterface(t *testing.T) {
	t.Parallel()

	api, err := openNativeAPI()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := api.close(); err != nil {
			t.Error(err)
		}
	})
	dict := nativeDictionary(t, api, `<key>SearchDomains</key><array><string>search.example</string></array>`)

	key, err := api.makeString("State:/Network/Service/search-only/DNS")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { api.cfRelease(key) })

	var (
		arrayCreate func(uintptr, *uintptr, int64, uintptr) uintptr
		retain      func(uintptr) uintptr
	)

	purego.RegisterLibFunc(&arrayCreate, api.coreFoundation, "CFArrayCreate")
	purego.RegisterLibFunc(&retain, api.coreFoundation, "CFRetain")
	api.scDynamicStoreCopyKeyList = func(uintptr, uintptr) uintptr { return arrayCreate(0, &key, 1, 0) }
	api.scDynamicStoreCopyValue = func(_ uintptr, requested uintptr) uintptr {
		name, err := api.goString(requested)
		if err != nil {
			t.Error(err)
			return 0
		}

		if name == "State:/Network/Service/search-only/DNS" {
			return retain(dict)
		}

		return 0
	}
	api.scError = func() int32 { return 2002 }

	state := dnsSnapshot{}
	if err := api.readServices(0, &state); err != nil {
		t.Fatalf("search-only service queried unavailable interface: %v", err)
	}

	if len(state.Search) != 1 || state.Search[0] != "search.example" {
		t.Fatalf("search domains lost: %+v", state)
	}
}
