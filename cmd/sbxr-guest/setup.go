package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/albertsko/sbxr/internal/protocol"
)

func metadata(ctx context.Context, client *http.Client, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://sbxr.internal/"+path, nil)
	if err != nil {
		return nil, fmt.Errorf("build metadata request: %w", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("get guest settings: %w", err)
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("guest settings: %s", resp.Status)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read guest settings: %w", err)
	}

	return data, nil
}

func mountProjects(ctx context.Context, client *http.Client) error {
	data, err := metadata(ctx, client, "shares")
	if err != nil {
		return err
	}

	var shares []protocol.Share
	if err := json.Unmarshal(data, &shares); err != nil {
		return fmt.Errorf("decode shares: %w", err)
	}

	for i, s := range shares {
		if err := os.MkdirAll(s.Path, 0o750); err != nil {
			return fmt.Errorf("prepare guest mount: %w", err)
		}

		if exec.CommandContext(ctx, "mountpoint", "-q", "--", s.Path).Run() == nil { //nolint:gosec // The host selects the guest mount path.
			continue
		}

		options := "rw"
		if s.ReadOnly {
			options = "ro"
		}

		if err := exec.CommandContext(ctx, "mount", "-t", "virtiofs", "-o", options, fmt.Sprintf("sbxr%d", i), s.Path).Run(); err != nil { //nolint:gosec // The host selects the guest mount path.
			return fmt.Errorf("mount project: %w", err)
		}
	}

	return nil
}

func syncClock(ctx context.Context, client *http.Client) error {
	data, err := metadata(ctx, client, "time")
	if err != nil {
		return err
	}

	sec, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return errors.New("invalid host clock")
	}

	delta := time.Since(time.Unix(sec, 0))
	if delta > 3*time.Second || delta < -3*time.Second {
		if err := exec.CommandContext(ctx, "date", "-s", "@"+strconv.FormatInt(sec, 10)).Run(); err != nil { //nolint:gosec // The argument is a parsed timestamp.
			return fmt.Errorf("resync guest clock: %w", err)
		}
	}

	return nil
}

func configurePorts(ctx context.Context, client *http.Client) error {
	data, err := metadata(ctx, client, "port-base")
	if err != nil {
		return err
	}

	base, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || base < 16384 || base > 65536-512 {
		return errors.New("invalid physical host Docker port range")
	}

	if err := os.WriteFile("/proc/sys/net/ipv4/ip_local_port_range", fmt.Appendf(nil, "%d %d", base, base+511), 0o600); err != nil {
		return fmt.Errorf("set automatic Docker port range: %w", err)
	}

	return nil
}
