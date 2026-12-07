package vmrun

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
	"github.com/albertsko/sbxr/internal/vm"
)

func TestInstallNeedsAckAndExit(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, script string
		published    bool
	}{
		{"childExitWithoutAck", "exit 0", false},
		{"interruptedStream", "printf SBXR", false},
		{"invalidAck", "printf NOT-OKAY", false},
		{"successAckAndCleanExit", "printf 'SBXR-OK\\n'", true},
		{"successAckThenCrash", "printf 'SBXR-OK\\n'; exit 3", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			store := vmstore.Store{State: filepath.Join(root, "state"), Run: "/tmp/sbxr-test"}
			cfg := vm.DefaultConfig(
				vm.Image{Ref: "fixture", Digest: "sha256:" + strings.Repeat("a", 64)},
				runtime.GOARCH,
			)
			cfg.DiskGiB = 1
			err := store.Create("test", cfg, func(_ string, _ *os.File) error {
				child := exec.CommandContext(t.Context(), "/bin/sh", "-c", tc.script)

				reader, writer, err := os.Pipe()
				if err != nil {
					return fmt.Errorf("start fixture: %w", err)
				}
				defer reader.Close()
				defer writer.Close()

				child.Stdout = writer
				if err := child.Start(); err != nil {
					return fmt.Errorf("start fixture: %w", err)
				}

				writer.Close()

				transfer := make(chan error, 1)
				go func() {
					transfer <- sendLayers(struct {
						io.ReadCloser
						io.Writer
					}{reader, io.Discard}, root, nil)
				}()

				return completeInstall(t.Context(), child, transfer, nil)
			})

			_, statErr := os.Stat(filepath.Join(store.State, "vms", "test"))
			if (err == nil) != tc.published || (statErr == nil) != tc.published {
				t.Fatalf("create error = %v, published = %t, want published = %t", err, statErr == nil, tc.published)
			}
		})
	}
}

func TestInstallCancellationReapsChild(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())

	child := exec.CommandContext(t.Context(), "/bin/sh", "-c", "exec sleep 30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer child.Process.Kill()

	cancel()

	transfer := make(chan error, 1)
	transfer <- nil

	done := make(chan error, 1)
	go func() { done <- completeInstall(ctx, child, transfer, nil) }()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled install succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled install did not terminate and reap child")
	}

	if child.ProcessState == nil {
		t.Fatal("child not reaped")
	}
}

func TestChildParentLossRetainsLock(t *testing.T) {
	if os.Getenv("SBXR_TEST_CHILD_PARENT_LOSS") == "1" {
		if err := Child(); err != nil {
			t.Fatal(err)
		}

		return
	}

	t.Parallel()
	root := t.TempDir()
	store := vmstore.Store{State: filepath.Join(root, "state")}
	lock, err := store.Lock("held")
	if err != nil {
		t.Fatal(err)
	}

	params, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer params.Close()
	defer writer.Close()

	lifetime, parent, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer lifetime.Close()
	defer parent.Close()

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	child := exec.CommandContext(t.Context(), executable, "-test.run=^TestChildParentLossRetainsLock$")

	child.Env = append(os.Environ(), "SBXR_TEST_CHILD_PARENT_LOSS=1")

	child.ExtraFiles = []*os.File{params, lifetime, lock}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer child.Process.Kill()

	lock.Close()

	if other, err := store.Lock("held"); err == nil {
		other.Close()
		t.Fatal("inherited lock did not retain ownership")
	}

	parent.Close()

	done := make(chan error, 1)
	go func() { done <- child.Wait() }()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("parent loss did not terminate child")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("orphaned child stayed alive")
	}

	other, err := store.Lock("held")
	if err != nil {
		t.Fatalf("reaped child retained lock: %v", err)
	}

	other.Close()
}

//nolint:paralleltest // AllocsPerRun requires a serial test.
func TestInvalidLayerValidationAllocations(t *testing.T) {
	allocations := testing.AllocsPerRun(10, func() {
		if err := sendLayer(io.Discard, "", proto.Layer{Digest: "invalid"}); err == nil {
			t.Fatal("invalid digest accepted")
		}
	})
	if allocations > 10 {
		t.Fatalf("invalid descriptor validation allocated %.0f times, want at most 10", allocations)
	}
}

func TestChildExitUnblocksPendingAccept(t *testing.T) {
	t.Parallel()

	for _, cancelChild := range []bool{false, true} {
		t.Run(fmt.Sprint(cancelChild), func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()

			script := "exit 0"
			if cancelChild {
				script = "exec sleep 30"
			}

			child := exec.CommandContext(t.Context(), "/bin/sh", "-c", script)
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			defer child.Process.Kill()

			transfer := make(chan error, 1)

			go func() {
				conn, err := listener.Accept()
				if err == nil {
					conn.Close()

					err = fmt.Errorf("unexpected connection")
				}

				transfer <- err
			}()

			done := make(chan error, 1)
			go func() { done <- completeInstall(ctx, child, transfer, listener.Close) }()

			if cancelChild {
				cancel()
			}

			select {
			case err := <-done:
				if err == nil || child.ProcessState == nil {
					t.Fatalf("incomplete install returned %v, process state %v", err, child.ProcessState)
				}
			case <-time.After(time.Second):
				t.Fatal("pending Accept was not unblocked after child termination")
			}
		})
	}
}

func TestInstallFailureNotPublished(t *testing.T) {
	t.Parallel()

	const message = "escaping layer name ../escape"

	var frame bytes.Buffer
	frame.WriteString("SBXR-ER\n")

	if err := binary.Write(&frame, binary.BigEndian, uint32(len(message))); err != nil {
		t.Fatal(err)
	}

	frame.WriteString(message)

	store := vmstore.Store{State: filepath.Join(t.TempDir(), "state"), Run: "/tmp/sbxr-test"}
	cfg := vm.DefaultConfig(vm.Image{Ref: "failure-frame", Digest: "sha256:" + strings.Repeat("a", 64)}, runtime.GOARCH)
	cfg.DiskGiB = 1

	err := store.Create("failed", cfg, func(_ string, _ *os.File) error {
		reader, writer, err := os.Pipe()
		if err != nil {
			return fmt.Errorf("create failure pipe: %w", err)
		}
		defer reader.Close()
		defer writer.Close()

		child := exec.CommandContext(t.Context(), "/bin/cat")
		child.Stdin = &frame

		child.Stdout = writer
		if err := child.Start(); err != nil {
			return fmt.Errorf("start peer: %w", err)
		}

		writer.Close()

		transfer := make(chan error, 1)
		go func() {
			transfer <- sendLayers(struct {
				io.ReadCloser
				io.Writer
			}{reader, io.Discard}, store.Cache, nil)
		}()

		return completeInstall(t.Context(), child, transfer, nil)
	})
	if err == nil || !strings.Contains(err.Error(), message) {
		t.Fatalf("install error = %v, want guest message %q", err, message)
	}

	if _, err := os.Stat(filepath.Join(store.State, "vms", "failed")); !os.IsNotExist(err) {
		t.Fatalf("failed install published: %v", err)
	}
}

func TestInstallFailureDuringUpload(t *testing.T) {
	t.Parallel()

	host, guest := net.Pipe()
	defer host.Close()
	defer guest.Close()

	if err := host.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	if err := guest.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	cache := t.TempDir()
	digest := strings.Repeat("a", 64)

	dir := filepath.Join(cache, "blobs", "sha256")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, digest), make([]byte, 65536), 0o600); err != nil {
		t.Fatal(err)
	}

	peer := make(chan error, 1)

	go func() {
		var count int
		if err := guestapi.ReadFrame(guest, &count); err != nil {
			peer <- err
			return
		}

		peer <- proto.WriteInstallResult(guest, errors.New("format VM disk failed"))

		guest.Close()
	}()

	err := sendLayers(host, cache, []proto.Layer{{Digest: "sha256:" + digest, Size: 65536}})
	if err == nil || !strings.Contains(err.Error(), "format VM disk failed") {
		t.Errorf("early installer failure was lost: %v", err)
	}

	if err := <-peer; err != nil {
		t.Errorf("guest could not send failure: %v", err)
	}
}

func TestInstallLocalFailureUnblocksAcknowledgement(t *testing.T) {
	t.Parallel()

	host, guest := net.Pipe()
	defer host.Close()
	defer guest.Close()

	if err := host.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)

	go func() {
		var count int
		if err := guestapi.ReadFrame(guest, &count); err != nil {
			done <- err
			return
		}

		_, err := io.Copy(io.Discard, guest)
		done <- err
	}()

	err := sendLayers(host, t.TempDir(), []proto.Layer{{Digest: "sha256:" + strings.Repeat("b", 64), Size: 1}})
	if !errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "timeout") {
		t.Fatalf("local failure did not unblock acknowledgement: %v", err)
	}

	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
