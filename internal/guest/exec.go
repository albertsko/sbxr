// Package guest supervises the VM and runs commands from its owner.
package guest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/albertsko/sbxr/internal/proto"
)

func bootToken(cmdline string) (string, error) {
	for field := range strings.FieldsSeq(cmdline) {
		if token, ok := strings.CutPrefix(field, "sbxr.token="); ok && token != "" {
			return token, nil
		}
	}

	return "", errors.New("missing sbxr.token kernel parameter")
}

// Keep draining the pipe after the limit so the child can exit.
type output struct {
	data     bytes.Buffer
	overflow bool
}

func (o *output) Write(p []byte) (int, error) {
	const limit = 4 << 20

	n := min(len(p), limit-o.data.Len())
	o.overflow = o.overflow || n < len(p)
	o.data.Write(p[:n])

	return len(p), nil
}

type supervisor struct {
	mu       sync.Mutex
	children map[int]bool
	defaults profile
	work     *workload
}

func (s *supervisor) execute(ctx context.Context, req proto.Request) proto.Response {
	var res proto.Response

	if req.Op != proto.OpExec || len(req.Args) == 0 || req.Args[0] == "" {
		res.ExitCode = 1
		res.Error = "expected exec with a command"

		return res
	}

	var stdout, stderr output

	s.mu.Lock()
	defaults := s.defaults
	s.mu.Unlock()

	cmd := defaults.command(ctx, req.Args)
	cmd.Stdin = bytes.NewReader(req.Stdin)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.WaitDelay = time.Second
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}

	err := s.start(cmd)
	if err == nil {
		err = s.wait(cmd)
	}

	res.Stdout = stdout.data.Bytes()
	res.Stderr = stderr.data.Bytes()
	res.ExitCode = cmd.ProcessState.ExitCode()

	var exit *exec.ExitError

	switch {
	case stdout.overflow || stderr.overflow:
		res.Error = "command output exceeds 4 MiB per stream"
		res.ExitCode = 1
	case errors.As(err, &exit):
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			res.ExitCode = 128 + int(status.Signal())
		}
	case err != nil:
		res.Error = err.Error()
		res.ExitCode = 1
	}

	return res
}

func handshake(conn io.ReadWriter, hello proto.Hello) (proto.Request, error) {
	var req proto.Request

	if err := json.NewEncoder(conn).Encode(hello); err != nil {
		return req, fmt.Errorf("send guest hello: %w", err)
	}

	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		return req, fmt.Errorf("read owner request: %w", err)
	}

	return req, nil
}

func (s *supervisor) serve(conn io.ReadWriteCloser, req proto.Request, logger *log.Logger) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() {
		_, _ = io.Copy(io.Discard, conn)

		cancel()
	}()

	reply(conn, s.execute(ctx, req), logger)
}

func reply(conn io.WriteCloser, res proto.Response, logger *log.Logger) {
	if err := json.NewEncoder(conn).Encode(res); err != nil {
		logger.Printf("send response: %v", err)
	}

	_ = conn.Close()
}
