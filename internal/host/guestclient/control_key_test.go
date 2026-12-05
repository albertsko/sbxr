package guestclient_test

import (
	"encoding/json/jsontext"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestBindControlCapabilitiesFallback(t *testing.T) {
	t.Parallel()

	for _, code := range []string{"unknown_method", "forbidden"} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()

			dir, err := shortSocketDir()
			if err != nil {
				t.Fatal(err)
			}

			t.Cleanup(func() {
				if err := os.RemoveAll(dir); err != nil {
					t.Error(err)
				}
			})

			path := filepath.Join(dir, "agent.sock")

			listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", path)
			if err != nil {
				t.Fatal(err)
			}

			served := make(chan []guestapi.Method, 1)

			go func() {
				var methods []guestapi.Method
				defer func() { served <- methods }()

				for {
					conn, err := listener.Accept()
					if errors.Is(err, net.ErrClosed) {
						return
					}

					if err != nil {
						t.Error(err)
						return
					}

					methods = append(methods, replyToBind(t, conn, code))
				}
			}()

			got, bindErr := guestclient.New(path).
				BindControlCapabilities(t.Context(), "test-boot", guestclient.NewControlToken())
			if err := listener.Close(); err != nil {
				t.Error(err)
			}

			methods := <-served
			want := []guestapi.Method{guestapi.MethodBindControlCapabilities}

			if code == "unknown_method" {
				want = append(want, guestapi.MethodBindControl)

				if bindErr != nil || !got.Bound || got.DockerInputFrames {
					t.Error("legacy fallback must bind with framing off")
				}
			} else if remote, ok := errors.AsType[*guestclient.RemoteError](bindErr); !ok || remote.Code != code {
				t.Error("capability binding did not return forbidden")
			}

			if !slices.Equal(methods, want) {
				t.Errorf("methods = %v, want %v", methods, want)
			}
		})
	}
}

func replyToBind(t *testing.T, conn net.Conn, code string) guestapi.Method {
	t.Helper()

	defer func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	}()

	var hello guestapi.Hello
	if err := guestapi.ReadFrame(conn, &hello); err != nil {
		t.Error(err)
		return ""
	}

	var req guestapi.Request
	if err := guestapi.ReadFrame(conn, &req); err != nil {
		t.Error(err)
		return ""
	}

	resp := guestapi.Response{ID: req.ID}
	if req.Method == guestapi.MethodBindControl {
		resp.Result = jsontext.Value(`{"bound":true}`)
	} else {
		resp.Error = &guestapi.ResponseError{Code: code, Message: "bind rejected"}
	}

	if err := guestapi.WriteFrame(conn, resp); err != nil {
		t.Error(err)
	}

	return req.Method
}
