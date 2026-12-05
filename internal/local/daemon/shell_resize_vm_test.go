//go:build vm

package daemon_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/jsonrpc"
	"github.com/albertsko/sbxr/internal/proto/api"
)

func testG14ShellResize(t *testing.T, socket string) {
	t.Helper()

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	if err := conn.SetDeadline(time.Now().Add(unitVMBootTimeout)); err != nil {
		t.Fatal(err)
	}

	request := api.HostShellRequest{Name: unitVMHostName, Rows: 31, Columns: 97}
	if err := jsonrpc.NewWriter(conn).WriteRequest(1, api.MethodHostShell, request); err != nil {
		t.Fatal(err)
	}

	var opened api.HostShellResult

	buffered, err := jsonrpc.NewReader(conn).ReadSwitchResponse(1, &opened)
	if err != nil || opened.Capability == "" {
		t.Fatalf("shell did not return a capability: %v", err)
	}

	if err := conn.SetDeadline(time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	output := bufio.NewScanner(io.MultiReader(bytes.NewReader(buffered), conn))
	requireG14Size(t, conn, output, "31 97")
	requireWrongResizePeer(t, socket, opened.Capability)
	requireG14Size(t, conn, output, "31 97")

	for _, size := range []api.HostShellResizeRequest{
		{Capability: opened.Capability, Rows: 45, Columns: 110},
		{Capability: opened.Capability, Rows: 53, Columns: 137},
	} {
		unitVMCall(t, socket, 2, api.MethodHostShellResize, size, nil)
		requireG14Size(t, conn, output, fmt.Sprintf("%d %d", size.Rows, size.Columns))
	}

	if _, err := io.WriteString(conn, "exit\n"); err != nil {
		t.Fatal(err)
	}

	for output.Scan() {
	}

	if err := output.Err(); err != nil {
		t.Fatalf("wait for shell teardown: %v", err)
	}

	requireResizeRejected(t, socket, opened.Capability)

	var stopped api.HostStopResult
	unitVMCall(t, socket, 3, api.MethodHostStop, api.HostStopRequest{Name: unitVMHostName}, &stopped)
	requireResizeRejected(t, socket, opened.Capability)

	var status api.HostStatusResult
	unitVMCall(t, socket, 4, api.MethodHostStatus, api.HostStatusRequest{Name: unitVMHostName}, &status)

	if status.Host.State != api.HostStateStopped || len(status.Host.Processes) != 0 {
		t.Fatalf("expired resize woke the VM: state %s, processes %+v", status.Host.State, status.Host.Processes)
	}
}

func requireG14Size(t *testing.T, conn net.Conn, output *bufio.Scanner, want string) {
	t.Helper()

	// An echoed command cannot contain the literal record separator.
	if _, err := io.WriteString(conn, `printf '\036%s\n' "$(stty size)"`+"\n"); err != nil {
		t.Fatal(err)
	}

	for output.Scan() {
		if _, size, found := strings.Cut(output.Text(), "\x1e"); found {
			if size != want {
				t.Fatalf("guest terminal size = %q, want %q", size, want)
			}

			return
		}
	}

	t.Fatalf("guest did not report size %q: %v", want, output.Err())
}

func requireWrongResizePeer(t *testing.T, socket, capability string) {
	t.Helper()

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestInstalledUnitRecovery$")

	cmd.Env = append(os.Environ(), "SBXR_TEST_RESIZE_PEER_SOCKET="+socket, "SBXR_TEST_RESIZE_CAPABILITY="+capability)

	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("different process resize: %v: %s", err, output)
	}
}

func requireResizeRejected(t *testing.T, socket, capability string) {
	t.Helper()

	err := unitVMTryCall(socket, 5, api.MethodHostShellResize, api.HostShellResizeRequest{
		Capability: capability, Rows: 77, Columns: 166,
	}, nil)

	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || rpcErr.Data.Code != api.ErrorCodeNotFound || rpcErr.Message != "not found: shell session is not active" {
		t.Fatalf("expected static inactive session error, got %v", err)
	}
}
