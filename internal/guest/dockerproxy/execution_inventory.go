package dockerproxy

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

func (proxy *Proxy) executionInventory(ctx context.Context) (uint32, uint32, error) {
	var containers []struct {
		ID    string `json:"Id"`
		State string `json:"State"`
	}
	if err := proxy.inspectJSON(ctx, "/containers/json", url.Values{"all": {"1"}}, &containers); err != nil {
		return 0, 0, err
	}

	var live, execs uint32

	const maxEntries = 4096
	if len(containers) > maxEntries {
		return 0, 0, errors.New("container inventory exceeded limit")
	}

	for _, c := range containers {
		switch c.State {
		case "running", "paused", "restarting":
			live++
		case "created", "exited", "dead":
			continue
		default:
			return 0, 0, errors.New("unclassified engine container state")
		}

		count, err := proxy.runningExecs(ctx, c.ID)
		if err != nil {
			return 0, 0, err
		}

		execs += count
	}

	return live, execs, nil
}

func (proxy *Proxy) runningExecs(ctx context.Context, id string) (uint32, error) {
	if !validEngineID(id) {
		return 0, errors.New("invalid container inventory ID")
	}

	var meta struct {
		ExecIDs []string `json:"ExecIDs"`
	}
	if err := proxy.inspectJSON(ctx, "/containers/"+id+"/json", nil, &meta); err != nil {
		return 0, err
	}

	if len(meta.ExecIDs) > 4096 {
		return 0, errors.New("exec inventory exceeded limit")
	}

	var count uint32

	for _, execID := range meta.ExecIDs {
		if !validEngineID(execID) {
			return 0, errors.New("invalid exec inventory ID")
		}

		var meta struct {
			Running bool `json:"Running"`
		}
		if err := proxy.inspectJSON(ctx, "/exec/"+execID+"/json", nil, &meta); err != nil {
			return 0, err
		}

		if meta.Running {
			count++
		}
	}

	return count, nil
}

func validEngineID(id string) bool {
	return len(id) == 64 && strings.Trim(id, "0123456789abcdef") == ""
}

func (proxy *Proxy) inspectJSON(ctx context.Context, path string, query url.Values, result any) error {
	response, err := proxy.internalGet(ctx, path, query)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()

	body, err := readBoundedResponse(response, maxMetadataBody)
	if err != nil {
		return fmt.Errorf("read engine inventory: %w", err)
	}

	if response.StatusCode != http.StatusOK {
		return dockerResponseError(response.StatusCode, body)
	}

	if err := json.Unmarshal(body, result); err != nil {
		return fmt.Errorf("decode engine inventory: %w", err)
	}

	return nil
}
