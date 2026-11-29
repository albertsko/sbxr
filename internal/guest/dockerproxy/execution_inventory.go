package dockerproxy

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

const (
	engineInfoPath    = "/info"
	containerListPath = "/containers/json"
)

func (proxy *Proxy) executionInventory(ctx context.Context) (uint32, uint32, error) {
	if err := proxy.requireInactiveSwarm(ctx); err != nil {
		return 0, 0, err
	}

	var containers []struct {
		ID    string `json:"Id"`
		State string `json:"State"`
	}
	if err := proxy.inspectJSON(ctx, containerListPath, url.Values{"all": {"1"}}, &containers); err != nil {
		return 0, 0, err
	}

	var live, execs uint32

	const maxEntries = 4096

	if containers == nil {
		return 0, 0, errors.New("missing container inventory")
	}

	if len(containers) > maxEntries {
		return 0, 0, errors.New("container inventory exceeded limit")
	}

	for _, c := range containers {
		if !validEngineID(c.ID) {
			return 0, 0, errors.New("invalid container inventory ID")
		}

		switch c.State {
		case "running", "paused", "restarting":
			live++
		case "created", "exited", "dead":
			if err := proxy.requireStoppedContainer(ctx, c.ID, c.State); err != nil {
				return 0, 0, err
			}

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

func (proxy *Proxy) requireInactiveSwarm(ctx context.Context) error {
	var info struct {
		Swarm struct {
			LocalNodeState   string `json:"LocalNodeState"`
			ControlAvailable *bool  `json:"ControlAvailable"`
			Error            string `json:"Error"`
		} `json:"Swarm"`
	}
	if err := proxy.inspectJSON(ctx, engineInfoPath, nil, &info); err != nil {
		return err
	}

	// A worker can receive tasks and a manager can schedule them even with no current containers.
	swarm := info.Swarm
	if swarm.LocalNodeState != "inactive" || swarm.ControlAvailable == nil || *swarm.ControlAvailable || swarm.Error != "" {
		return errors.New("engine swarm scheduler is not known inactive")
	}

	return nil
}

// Moby marks a pending restart as restarting throughout backoff. A policy alone is not pending work.
func (proxy *Proxy) requireStoppedContainer(ctx context.Context, id, state string) error {
	var meta struct {
		ID    string `json:"Id"`
		State struct {
			Status     string `json:"Status"`
			Running    *bool  `json:"Running"`
			Restarting *bool  `json:"Restarting"`
		} `json:"State"`
	}
	if err := proxy.inspectJSON(ctx, "/containers/"+id+"/json", nil, &meta); err != nil {
		return err
	}

	if meta.ID != id || meta.State.Status != state || meta.State.Running == nil || *meta.State.Running ||
		meta.State.Restarting == nil || *meta.State.Restarting {
		return errors.New("container is not known stopped")
	}

	return nil
}

func (proxy *Proxy) runningExecs(ctx context.Context, id string) (uint32, error) {
	var meta struct {
		ID      string         `json:"Id"`
		ExecIDs jsontext.Value `json:"ExecIDs"`
	}
	if err := proxy.inspectJSON(ctx, "/containers/"+id+"/json", nil, &meta); err != nil {
		return 0, err
	}

	if meta.ID != id || len(meta.ExecIDs) == 0 {
		return 0, errors.New("incomplete container inspection")
	}

	var execIDs []string
	if err := json.Unmarshal(meta.ExecIDs, &execIDs); err != nil {
		return 0, fmt.Errorf("decode container exec IDs: %w", err)
	}

	if len(execIDs) > 4096 {
		return 0, errors.New("exec inventory exceeded limit")
	}

	var count uint32

	for _, execID := range execIDs {
		if !validEngineID(execID) {
			return 0, errors.New("invalid exec inventory ID")
		}

		var execution struct {
			ID          string `json:"ID"`
			ContainerID string `json:"ContainerID"`
			Running     *bool  `json:"Running"`
		}
		if err := proxy.inspectJSON(ctx, "/exec/"+execID+"/json", nil, &execution); err != nil {
			return 0, err
		}

		if execution.ID != execID || execution.ContainerID != id || execution.Running == nil {
			return 0, errors.New("incomplete exec inspection")
		}

		if *execution.Running {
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
