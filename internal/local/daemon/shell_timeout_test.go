package daemon

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/albertsko/sbxr/internal/local/jsonrpc"
	"github.com/albertsko/sbxr/internal/proto/api"
)

func TestShellAdmissionTimeout(t *testing.T) {
	t.Parallel()

	for _, parentDeadline := range []bool{false, true} {
		code := api.ErrorCodeWakeTimeout
		if parentDeadline {
			code = api.ErrorCodeDaemonUnreachable
		}

		t.Run(string(code), func(t *testing.T) {
			t.Parallel()
			service := newUnservedTestDaemon(t)
			actor := newReadinessHost(t)
			actor.daemon, actor.name = service, testHostName
			service.hosts[testHostName] = actor
			actor.ready.Store(true)
			actor.power.blocked = true

			listener := shellListener(t, filepath.Join(service.dirs.Runtime, "shell.sock"))

			client, err := net.DialUnix("unix", nil, listener.Addr().(*net.UnixAddr))
			if err != nil {
				t.Fatal(err)
			}

			defer func() { _ = client.Close() }()

			server := acceptShellConn(t, listener)
			if err := jsonrpc.NewWriter(client).
				WriteRequest(1, api.MethodHostShell, api.HostShellRequest{Name: testHostName}); err != nil {
				t.Fatal(err)
			}

			synctest.Test(t, func(t *testing.T) {
				if _, _, err := actor.wakes.Join(time.Now(), 0); err != nil {
					t.Fatal(err)
				}

				ctx := t.Context()

				if parentDeadline {
					var cancel context.CancelFunc

					ctx, cancel = context.WithTimeout(ctx, time.Second)
					defer cancel()
				}

				service.handleConnection(ctx, server)
			})

			err = jsonrpc.NewReader(client).ReadResponse(1, nil)

			rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
			if !ok || rpcErr.Data.Code != code || (!parentDeadline && rpcErr.Message != errWakeTimeout.Error()) {
				t.Fatalf("shell admission returned %v, want %s", err, code)
			}
		})
	}
}
