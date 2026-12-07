package agent

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"sync"
	"time"

	"github.com/albertsko/sbxr/internal/guest/workload"
	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
	"golang.org/x/sys/unix"
)

func (s *Server) serveExec(ctx context.Context, conn net.Conn) error {
	var setup proto.ExecSetup
	if err := guestapi.ReadFrame(conn, &setup); err != nil {
		return fmt.Errorf("read exec request: %w", err)
	}

	if err := validateSessionID(setup.SessionID); err != nil {
		return writeResizeResult(conn, err)
	}

	request := setup.Request

	if err := request.Validate(); err != nil {
		return writeResizeResult(conn, err)
	}

	if s.config.Workload == nil {
		return writeResizeResult(conn, fmt.Errorf("workload unavailable"))
	}

	inputR, inputW, err := os.Pipe()
	if err != nil {
		return writeResizeResult(conn, err)
	}

	defer func() { _ = inputR.Close(); _ = inputW.Close() }()

	outputR, outputW, err := os.Pipe()
	if err != nil {
		return writeResizeResult(conn, err)
	}

	defer func() { _ = outputR.Close(); _ = outputW.Close() }()

	errorR, errorW, err := os.Pipe()
	if err != nil {
		return writeResizeResult(conn, err)
	}

	defer func() { _ = errorR.Close(); _ = errorW.Close() }()

	execution, err := s.config.Workload.Exec(ctx, request, []*os.File{inputR, outputW, errorW})
	if err != nil {
		return writeResizeResult(conn, err)
	}
	defer execution.Close()

	_ = inputR.Close()
	_ = outputW.Close()
	_ = errorW.Close()

	disconnected := make(chan struct{})

	disconnect := sync.OnceFunc(func() { close(disconnected) })
	if !s.addExecSession(setup.SessionID, disconnect) {
		_ = execution.Signal(unix.SIGKILL)
		return writeResizeResult(conn, fmt.Errorf("exec session already exists"))
	}

	defer s.removeExecSession(setup.SessionID)

	if err := writeResizeResult(conn, nil); err != nil {
		_ = execution.Signal(unix.SIGKILL)
		return err
	}

	if execution.Console != nil {
		_ = inputW.Close()
		_ = outputR.Close()
		inputW = execution.Console
		outputR = execution.Console
	}

	var (
		output  sync.WaitGroup
		writeMu sync.Mutex
	)

	send := func(frame proto.ExecFrame) error {
		writeMu.Lock()
		defer writeMu.Unlock()

		return proto.WriteExecFrame(conn, frame)
	}

	for _, stream := range []struct {
		file *os.File
		kind byte
	}{{outputR, 3}, {errorR, 4}} {
		output.Go(func() { copyExecOutput(stream.file, stream.kind, send) })
	}

	stopWatching := watchExecDisconnect(ctx, conn, disconnect)
	defer stopWatching()

	inputDone := make(chan struct{})
	go func() { defer close(inputDone); defer disconnect(); readExecInput(conn, inputW, execution) }()

	defer func() {
		_ = conn.Close()
		if execution.Console == nil {
			_ = inputW.Close()
		} else {
			_ = execution.Console.SetWriteDeadline(time.Now())
		}

		<-inputDone
	}()

	completed := make(chan struct{})

	cleanupDone := make(chan struct{})
	go func() {
		defer close(cleanupDone)

		select {
		case <-disconnected:
			_ = conn.Close()
			if execution.Console == nil {
				_ = inputW.Close()
				_ = outputR.Close()
			} else {
				_ = execution.Console.SetDeadline(time.Now())
			}

			_ = errorR.Close()

			terminateExecGroup(ctx, execution)
		case <-completed:
		}
	}()

	result := <-execution.Done

	output.Wait()
	close(completed)
	<-cleanupDone

	code := result.Code

	data := make([]byte, 4)
	binary.BigEndian.PutUint32(data, uint32(code)) // #nosec G115 -- wait status is an 8-bit exit code or 128+signal.

	s.finishExecSession(setup.SessionID)

	return send(proto.ExecFrame{Type: 6, Data: data})
}

func copyExecOutput(file *os.File, kind byte, send func(proto.ExecFrame) error) {
	buffer := make([]byte, 32<<10)
	for {
		n, err := file.Read(buffer)
		if n > 0 {
			if send(proto.ExecFrame{Type: kind, Data: buffer[:n]}) != nil {
				return
			}
		}

		if err != nil {
			return
		}
	}
}

func readExecInput(conn net.Conn, input *os.File, execution *workload.Execution) {
	eof := false
	inputClosed := false

	for {
		frame, err := proto.ReadExecFrame(conn)
		if err != nil {
			return
		}

		switch frame.Type {
		case 1:
			if eof {
				return
			}

			if inputClosed {
				continue
			}

			if _, err := input.Write(frame.Data); err != nil {
				inputClosed = true

				if execution.Console == nil {
					_ = input.Close()
				}
			}
		case 2:
			if eof {
				return
			}

			eof = true

			if inputClosed {
				continue
			}

			closeExecInput(input, execution.Console != nil)
		case 5:
			rows, cols := binary.BigEndian.Uint16(frame.Data[:2]), binary.BigEndian.Uint16(frame.Data[2:])
			if rows == 0 || cols == 0 || execution.Resize(rows, cols) != nil {
				return
			}
		default:
			return
		}
	}
}

func terminateExecGroup(ctx context.Context, execution *workload.Execution) {
	_ = execution.Signal(unix.SIGHUP)
	_ = execution.Signal(unix.SIGTERM)

	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()

	select {
	case <-timer.C:
	case <-ctx.Done():
	}

	_ = execution.Signal(unix.SIGKILL)
}

func closeExecInput(input *os.File, terminal bool) {
	if terminal {
		_, _ = input.Write([]byte{4})
		return
	}

	_ = input.Close()
}
