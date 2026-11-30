package dockerproxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func recordBuildHistory(observation *guestapi.GuestActivity, active uint32, err error) {
	if err != nil {
		observation.Reason = "build_history_unavailable"
		return
	}

	observation.Counts.Builds = active
	// BuildKit v0.35.1 Control.Solve passes req.Internal directly to llbsolver.Solve.
	// An independent internal solve has no history record, including after its client disconnects.
	// The controller's buildCount is private. Positive history counts are only a lower bound.
	if observation.Reason == "" {
		observation.Reason = "internal_solve_inventory_unavailable"
	}
}

// activeSolves counts positive running records. An empty list alone is not a fence.
func (proxy *Proxy) activeSolves(ctx context.Context) (uint32, error) {
	if proxy.dockerSocket != defaultDockerSocket {
		return 0, errors.New("embedded builder endpoint is not configured")
	}

	// The pinned BuildKit emits active records before applying Buildx's 50-record limit to completed history.
	// Internal solves and solves not yet registered with history are not represented.
	cmd := exec.CommandContext(ctx, "/usr/bin/docker", "--host", "unix://"+defaultDockerSocket,
		"buildx", "--builder", "default", "history", "ls", "--filter", "status=running", "--format", "{{.Status}}")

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
