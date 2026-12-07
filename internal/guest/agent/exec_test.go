package agent

import (
	"bufio"
	"context"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/albertsko/sbxr/internal/guest/workload"
	"github.com/albertsko/sbxr/internal/proto"
)

func TestClosedChildStdinKeepsSession(t *testing.T) {
	t.Parallel()
	children := workload.NewChildren(t.Context(), false)

	input, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer writer.Close()

	output, childOutput, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	defer childOutput.Close()

	_, done, err := children.Start(
		"/bin/sh",
		[]string{"sh", "-c", "exec 0<&-; echo ready; sleep 0.1; echo result; exit 23"},
		[]*os.File{input, childOutput, childOutput},
	)
	if err != nil {
		t.Fatal(err)
	}

	input.Close()
	childOutput.Close()

	reader := bufio.NewReader(output)
	if line, err := reader.ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("readiness: %q %v", line, err)
	}

	client, guest := net.Pipe()
	defer client.Close()
	defer guest.Close()

	finished := make(chan struct{})
	go func() { defer close(finished); readExecInput(guest, writer, &workload.Execution{}) }()

	if err := proto.WriteExecFrame(client, proto.ExecFrame{Type: 1, Data: []byte("more input")}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-finished:
		t.Fatal("closed child stdin disconnected session")
	case <-time.After(30 * time.Millisecond):
	}

	if err := proto.WriteExecFrame(client, proto.ExecFrame{Type: 1, Data: []byte("discard this too")}); err != nil {
		t.Fatal(err)
	}

	if err := proto.WriteExecFrame(client, proto.ExecFrame{Type: 2, Data: nil}); err != nil {
		t.Fatal(err)
	}

	rest, err := io.ReadAll(reader)
	if err != nil || string(rest) != "result\n" {
		t.Fatalf("final output: %q %v", rest, err)
	}

	if exit := <-done; exit.Code != 23 {
		t.Fatalf("exit: %+v", exit)
	}

	client.Close()

	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("real disconnect not observed")
	}
}

func TestDisconnectCancellationSkipsGrace(t *testing.T) {
	t.Parallel()
	children := workload.NewChildren(t.Context(), false)

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()

	pid, done, err := children.Start(
		"/bin/sh",
		[]string{"sh", "-c", "trap '' HUP TERM; echo ready; exec sleep 30"},
		[]*os.File{os.Stdin, writer, writer},
	)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = children.Kill(pid, unix.SIGKILL); <-done }()

	if _, err := bufio.NewReader(reader).ReadString('\n'); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	finished := make(chan struct{})

	go func() {
		terminateExecGroup(
			ctx,
			&workload.Execution{Signal: func(signal unix.Signal) error { return children.Kill(pid, signal) }},
		)
		close(finished)
	}()

	select {
	case <-finished:
	case <-time.After(300 * time.Millisecond):
		t.Fatal("cancelled disconnect waited for five-second grace")
	}
}
