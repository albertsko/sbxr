package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/albertsko/sbxr/internal/guest/workload"
	"golang.org/x/sys/unix"
)

func (s *Server) children() (*workload.Children, context.CancelFunc) {
	if s.config.Workload != nil {
		return s.config.Workload.Children(), func() {}
	}

	ctx, cancel := context.WithCancel(context.Background())

	return workload.NewChildren(ctx, false), cancel
}

func (s *Server) commandOutput(ctx context.Context, path string, args ...string) ([]byte, error) {
	return s.helperOutput(ctx, path, false, args...)
}

func (s *Server) commandCombinedOutput(ctx context.Context, path string, args ...string) ([]byte, error) {
	return s.helperOutput(ctx, path, true, args...)
}

func (s *Server) helperOutput(ctx context.Context, path string, combined bool, args ...string) ([]byte, error) {
	children, cancel := s.children()
	defer cancel()

	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("helper pipe: %w", err)
	}

	defer func() { _ = reader.Close(); _ = writer.Close() }()

	argv := append([]string{path}, args...)

	stderr := writer
	if !combined {
		stderr, err = os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		if err != nil {
			return nil, fmt.Errorf("open helper stderr: %w", err)
		}
		defer func() { _ = stderr.Close() }()
	}

	pid, done, err := children.Start(path, argv, []*os.File{os.Stdin, writer, stderr})
	if err != nil {
		return nil, fmt.Errorf("exec helper: %w", err)
	}

	_ = writer.Close()
	output := make(chan helperOutput, 1)

	go func() { data, err := captureHelper(reader); output <- helperOutput{data: data, err: err} }()

	stop := context.AfterFunc(ctx, func() { _ = children.Kill(pid, unix.SIGKILL); _ = reader.Close() })
	defer stop()

	result := <-done

	data := <-output
	if result.Code != 0 || result.Signal != "" {
		return data.data, errors.Join(data.err, fmt.Errorf("helper exit %d %s", result.Code, result.Signal))
	}

	return data.data, data.err
}

type helperOutput struct {
	data []byte
	err  error
}

func captureHelper(reader io.Reader) ([]byte, error) {
	const limit = 1 << 20

	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if len(data) > limit {
		data = data[:limit]
		_, drainErr := io.Copy(io.Discard, reader)
		err = errors.Join(err, drainErr, errors.New("helper output truncated at 1 MiB"))
	}

	if err != nil {
		return data, fmt.Errorf("capture helper output: %w", err)
	}

	return data, nil
}
