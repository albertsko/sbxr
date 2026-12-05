package registry_test

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/registry"
	"github.com/google/go-containerregistry/pkg/crane"
	"github.com/google/go-containerregistry/pkg/v1/random"
)

func TestBlobTransfer(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	var config net.ListenConfig

	listener, err := config.Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	server := registry.Start(listener)
	defer func() {
		if err := server.Close(ctx); err != nil {
			t.Error(err)
		}
	}()

	image, err := random.Image(1<<16, 1)
	if err != nil {
		t.Fatal(err)
	}

	if err := crane.Push(
		image,
		listener.Addr().String()+"/test/prefix:v1",
		crane.Insecure,
		crane.WithContext(ctx),
	); err != nil {
		t.Fatal(err)
	}

	layers, err := image.Layers()
	if err != nil {
		t.Fatal(err)
	}

	digest, err := layers[0].Digest()
	if err != nil {
		t.Fatal(err)
	}

	size, err := layers[0].Size()
	if err != nil {
		t.Fatal(err)
	}

	for _, complete := range []bool{true, false} {
		gate, disarm, err := server.HoldBlob(digest.String())
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(disarm)

		reqCtx, stop := context.WithCancel(ctx)

		req, err := http.NewRequestWithContext(
			reqCtx,
			http.MethodGet,
			"http://"+listener.Addr().String()+"/v2/test/prefix/blobs/"+digest.String(),
			nil,
		)
		if err != nil {
			stop()
			t.Fatal(err)
		}

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			stop()
			t.Fatal(err)
		}

		select {
		case <-gate.Started():
		case <-ctx.Done():
			stop()

			_ = resp.Body.Close()

			t.Fatal("no flushed bytes")
		}

		var prefix [1024]byte

		_, err = io.ReadFull(resp.Body, prefix[:])
		if err != nil {
			stop()

			_ = resp.Body.Close()

			t.Fatal(err)
		}

		want := int64(len(prefix))

		if complete {
			gate.Release()

			var remaining bytes.Buffer

			_, err = remaining.ReadFrom(resp.Body)
			if err != nil || int64(remaining.Len())+want != size {
				t.Errorf("incomplete body after release: %d+%d/%d: %v", remaining.Len(), want, size, err)
			}

			want = size
		}

		stop()

		_ = resp.Body.Close()

		for {
			active, written := gate.Stats()
			if active == 0 {
				if written != want {
					t.Fatalf("complete=%t: wrote %d bytes, want %d", complete, written, want)
				}

				break
			}

			if ctx.Err() != nil {
				t.Fatal("registry did not observe cancellation")
			}

			time.Sleep(time.Millisecond)
		}

		disarm()
	}
}
