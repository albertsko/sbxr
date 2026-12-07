package agent

import (
	"context"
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
	children, cancel := s.children()
	defer cancel()

	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("helper pipe: %w", err)
	}

	defer func() { _ = reader.Close(); _ = writer.Close() }()

	argv := append([]string{path}, args...)

	pid, done, err := children.Start(path, argv, []*os.File{os.Stdin, writer, writer})
	if err != nil {
		return nil, fmt.Errorf("exec helper: %w", err)
	}

	_ = writer.Close()
	output := make(chan []byte, 1)

	go func() { data, _ := io.ReadAll(io.LimitReader(reader, 1<<20)); output <- data }()

	stop := context.AfterFunc(ctx, func() { _ = children.Kill(pid, unix.SIGKILL); _ = reader.Close() })
	defer stop()

	result := <-done

	data := <-output
	if result.Code != 0 || result.Signal != "" {
		return data, fmt.Errorf("helper exit %d %s", result.Code, result.Signal)
	}

	return data, nil
}
