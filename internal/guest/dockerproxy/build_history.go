package dockerproxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// activeSolves counts positive running records. An empty list alone is not a fence.
func (proxy *Proxy) activeSolves(ctx context.Context) (uint32, error) {
	if proxy.dockerSocket != defaultDockerSocket {
		return 0, errors.New("embedded builder endpoint is not configured")
	}

	cmd := exec.CommandContext(ctx, "/usr/bin/docker", "--host", "unix://"+defaultDockerSocket,
		"buildx", "history", "ls", "--format", "{{.Status}}")

	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return 0, fmt.Errorf("open build history output: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("start build history query: %w", err)
	}

	var (
		active   uint32
		parseErr error
	)

	lines := bufio.NewScanner(pipe)
	lines.Buffer(make([]byte, 256), 4096)

	for i := 0; lines.Scan(); i++ {
		if i >= 4096 {
			parseErr = errors.New("build history record limit exceeded")
			break
		}

		switch strings.ToLower(strings.TrimSpace(lines.Text())) {
		case "running":
			active++
		case "completed", "canceled", "cancelled", "error", "failed":
		default:
			parseErr = errors.New("unclassified build history record")
		}

		if parseErr != nil {
			break
		}
	}

	if err := errors.Join(parseErr, lines.Err(), pipe.Close(), cmd.Wait()); err != nil {
		return 0, fmt.Errorf("query embedded build history: %w", err)
	}

	return active, nil
}
