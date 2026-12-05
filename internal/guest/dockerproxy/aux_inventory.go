package dockerproxy

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/url"
	"slices"
	"time"
)

const (
	auxDeadline    = 250 * time.Millisecond
	auxMaxBody     = 512 << 10
	auxMaxDrivers  = 128
	auxInfoPath    = "/v1.52/info"
	auxPluginsPath = "/v1.52/plugins"
	auxUnknown     = "aux_inventory_unavailable"
	auxSwarm       = "swarm_not_inactive"
	auxManaged     = "managed_plugin_enabled"
	auxExternal    = "external_driver_registered"
	auxLegacy      = "legacy_driver_registration"
)

// auxiliaryInventory reads current state without activating a driver, reading a secret or recording route history.
func (proxy *Proxy) auxiliaryInventory(ctx context.Context) (bool, string) {
	ctx, cancel := context.WithTimeout(ctx, auxDeadline)
	defer cancel()

	info := proxy.auxRead(ctx, auxInfoPath, nil)
	if reason := auxInfoReason(info); reason != "" {
		return true, reason
	}

	// The pinned managed-plugin list returns [] (not null) when no enabled plugins match.
	plugins := proxy.auxRead(ctx, auxPluginsPath, url.Values{"filters": {`{"enabled":["true"]}`}})
	if reason := auxPluginReason(plugins); reason != "" {
		return true, reason
	}

	reason := legacyInventory(ctx, proxy.inventoryRoot)

	return reason != "", reason
}

func (proxy *Proxy) auxRead(ctx context.Context, path string, query url.Values) []byte {
	response, err := proxy.internalGet(ctx, path, query)
	if err != nil {
		return nil
	}
	defer func() { _ = response.Body.Close() }()

	return auxResponseBody(response)
}

func auxResponseBody(response *http.Response) []byte {
	if response.StatusCode != http.StatusOK || response.ContentLength > auxMaxBody {
		return nil
	}

	body, err := readBoundedResponse(response, auxMaxBody)
	if err != nil {
		return nil
	}

	return body
}

func auxPluginReason(body []byte) string {
	var plugins []struct {
		Enabled *bool `json:"Enabled"`
	}
	if json.Unmarshal(body, &plugins) != nil || plugins == nil || len(plugins) > auxMaxDrivers {
		return auxUnknown
	}

	for _, p := range plugins {
		if p.Enabled == nil || !*p.Enabled {
			return auxUnknown // An enabled-only query must not return disabled entries.
		}
	}

	if len(plugins) > 0 {
		return auxManaged
	}

	return ""
}

func auxInfoReason(body []byte) string {
	var info struct {
		Swarm struct {
			LocalNodeState   string
			ControlAvailable *bool
			Error            *string
			NodeID           string
			Nodes            int
			Managers         int
			RemoteManagers   []jsontext.Value
			Cluster          *jsontext.Value
		}
		Plugins struct {
			Volume        []string
			Network       []string
			Log           []string
			Authorization jsontext.Value
		}
	}
	if json.Unmarshal(body, &info) != nil {
		return auxUnknown
	}

	s := info.Swarm
	if s.ControlAvailable == nil || s.Error == nil || s.LocalNodeState == "" {
		return auxUnknown
	}

	switch s.LocalNodeState {
	case "pending", "active", "error", "locked":
		return auxSwarm
	case "inactive":
	default:
		return auxUnknown
	}

	if *s.ControlAvailable || *s.Error != "" || s.NodeID != "" ||
		s.Nodes != 0 || s.Managers != 0 || len(s.RemoteManagers) != 0 || s.Cluster != nil {
		return auxSwarm
	}

	// In rootful Linux Moby, authorization is null by default, unlike the populated built-in driver lists.
	var authorization []string

	p := info.Plugins
	if json.Unmarshal(p.Authorization, &authorization) != nil || p.Volume == nil || p.Network == nil || p.Log == nil {
		return auxUnknown
	}

	if len(authorization) > 0 ||
		!builtinDrivers(p.Volume, "local") ||
		!builtinDrivers(p.Network, "bridge", "host", "ipvlan", "macvlan", "null", "overlay") ||
		!builtinDrivers(
			p.Log,
			"awslogs",
			"fluentd",
			"gcplogs",
			"gelf",
			"journald",
			"json-file",
			"local",
			"splunk",
			"syslog",
		) {
		return auxExternal
	}

	return ""
}

func builtinDrivers(registered []string, builtins ...string) bool {
	if len(registered) > auxMaxDrivers {
		return false
	}

	for _, name := range registered {
		if !slices.Contains(builtins, name) {
			return false
		}
	}

	return true
}
