package dockerproxy

import (
	"net/http"
	"path"
	"regexp"
	"strings"
)

type requestClass uint8

const (
	requestUnknown requestClass = iota
	requestMetadata
	requestBound
	requestEngineObserved
)

type requestRoute struct {
	method string
	path   *regexp.Regexp
	class  requestClass
}

// These are Engine API routes from the docker-v29.10.1 daemon/server/router packages.
// Classification only determines evidence for idle. It does not authorize, reject, or rewrite a route.
var requestRoutes = []requestRoute{
	// checkpoint
	{http.MethodGet, routePattern(`/containers/.*/checkpoints`), requestMetadata},
	{http.MethodPost, routePattern(`/containers/.*/checkpoints`), requestEngineObserved},
	{http.MethodDelete, routePattern(`/containers/[^/]+/checkpoints/[^/]+`), requestBound},
	// container
	{http.MethodHead, routePattern(`/containers/.*/archive`), requestMetadata},
	{http.MethodGet, routePattern(`/containers/json`), requestMetadata},
	{http.MethodGet, routePattern(`/containers/.*/export`), requestBound},
	{http.MethodGet, routePattern(`/containers/.*/changes`), requestMetadata},
	{http.MethodGet, routePattern(`/containers/.*/json`), requestMetadata},
	{http.MethodGet, routePattern(`/containers/.*/top`), requestMetadata},
	{http.MethodGet, routePattern(`/containers/.*/logs`), requestBound},
	{http.MethodGet, routePattern(`/containers/.*/stats`), requestBound},
	{http.MethodGet, routePattern(`/containers/.*/attach/ws`), requestBound},
	{http.MethodGet, routePattern(`/exec/.*/json`), requestMetadata},
	{http.MethodGet, routePattern(`/containers/.*/archive`), requestBound},
	{http.MethodPost, routePattern(`/containers/create`), requestEngineObserved},
	{http.MethodPost, routePattern(`/containers/.*/kill`), requestEngineObserved},
	{http.MethodPost, routePattern(`/containers/.*/pause`), requestEngineObserved},
	{http.MethodPost, routePattern(`/containers/.*/unpause`), requestEngineObserved},
	{http.MethodPost, routePattern(`/containers/.*/restart`), requestEngineObserved},
	{http.MethodPost, routePattern(`/containers/.*/start`), requestEngineObserved},
	{http.MethodPost, routePattern(`/containers/.*/stop`), requestEngineObserved},
	{http.MethodPost, routePattern(`/containers/.*/wait`), requestBound},
	{http.MethodPost, routePattern(`/containers/.*/resize`), requestBound},
	{http.MethodPost, routePattern(`/containers/.*/attach`), requestBound},
	{http.MethodPost, routePattern(`/containers/.*/exec`), requestEngineObserved},
	{http.MethodPost, routePattern(`/exec/.*/start`), requestEngineObserved},
	{http.MethodPost, routePattern(`/exec/.*/resize`), requestBound},
	{http.MethodPost, routePattern(`/containers/.*/rename`), requestBound},
	{http.MethodPost, routePattern(`/containers/.*/update`), requestEngineObserved},
	{http.MethodPost, routePattern(`/containers/prune`), requestBound},
	{http.MethodPost, routePattern(`/commit`), requestBound},
	{http.MethodPut, routePattern(`/containers/.*/archive`), requestBound},
	{http.MethodDelete, routePattern(`/containers/.*`), requestEngineObserved},
	// image
	{http.MethodGet, routePattern(`/images/json`), requestMetadata},
	{http.MethodGet, routePattern(`/images/search`), requestBound},
	{http.MethodGet, routePattern(`/images/get`), requestBound},
	{http.MethodGet, routePattern(`/images/.*/get`), requestBound},
	{http.MethodGet, routePattern(`/images/.*/history`), requestMetadata},
	{http.MethodGet, routePattern(`/images/.*/json`), requestMetadata},
	{http.MethodGet, routePattern(`/images/.*/attestations`), requestMetadata},
	{http.MethodPost, routePattern(`/images/load`), requestBound},
	{http.MethodPost, routePattern(`/images/create`), requestBound},
	{http.MethodPost, routePattern(`/images/.*/push`), requestBound},
	{http.MethodPost, routePattern(`/images/.*/tag`), requestBound},
	{http.MethodPost, routePattern(`/images/prune`), requestBound},
	{http.MethodDelete, routePattern(`/images/.*`), requestBound},
	// system
	{http.MethodOptions, routePattern(`/.*`), requestMetadata},
	{http.MethodGet, routePattern(`/_ping`), requestMetadata},
	{http.MethodHead, routePattern(`/_ping`), requestMetadata},
	{http.MethodGet, routePattern(`/events`), requestBound},
	{http.MethodGet, routePattern(`/info`), requestMetadata},
	{http.MethodGet, routePattern(`/version`), requestMetadata},
	{http.MethodGet, routePattern(`/system/df`), requestBound},
	{http.MethodPost, routePattern(`/auth`), requestBound},
	// volume
	{http.MethodGet, routePattern(`/volumes`), requestMetadata},
	{http.MethodGet, routePattern(`/volumes/.*`), requestMetadata},
	{http.MethodPost, routePattern(`/volumes/create`), requestEngineObserved},
	{http.MethodPost, routePattern(`/volumes/prune`), requestEngineObserved},
	{http.MethodPut, routePattern(`/volumes/.*`), requestEngineObserved},
	{http.MethodDelete, routePattern(`/volumes/.*`), requestEngineObserved},
	// build
	{http.MethodPost, routePattern(`/build`), requestEngineObserved},
	{http.MethodPost, routePattern(`/build/prune`), requestBound},
	{http.MethodPost, routePattern(`/build/cancel`), requestBound},
	// session
	{http.MethodPost, routePattern(`/session`), requestEngineObserved},
	// swarm
	{http.MethodPost, routePattern(`/swarm/init`), requestEngineObserved},
	{http.MethodPost, routePattern(`/swarm/join`), requestEngineObserved},
	{http.MethodPost, routePattern(`/swarm/leave`), requestEngineObserved},
	{http.MethodGet, routePattern(`/swarm`), requestMetadata},
	{http.MethodGet, routePattern(`/swarm/unlockkey`), requestMetadata},
	{http.MethodPost, routePattern(`/swarm/update`), requestEngineObserved},
	{http.MethodPost, routePattern(`/swarm/unlock`), requestEngineObserved},
	{http.MethodGet, routePattern(`/services`), requestMetadata},
	{http.MethodGet, routePattern(`/services/[^/]+`), requestMetadata},
	{http.MethodPost, routePattern(`/services/create`), requestEngineObserved},
	{http.MethodPost, routePattern(`/services/[^/]+/update`), requestEngineObserved},
	{http.MethodDelete, routePattern(`/services/[^/]+`), requestEngineObserved},
	{http.MethodGet, routePattern(`/services/[^/]+/logs`), requestBound},
	{http.MethodGet, routePattern(`/nodes`), requestMetadata},
	{http.MethodGet, routePattern(`/nodes/[^/]+`), requestMetadata},
	{http.MethodDelete, routePattern(`/nodes/[^/]+`), requestEngineObserved},
	{http.MethodPost, routePattern(`/nodes/[^/]+/update`), requestEngineObserved},
	{http.MethodGet, routePattern(`/tasks`), requestMetadata},
	{http.MethodGet, routePattern(`/tasks/[^/]+`), requestMetadata},
	{http.MethodGet, routePattern(`/tasks/[^/]+/logs`), requestBound},
	{http.MethodGet, routePattern(`/secrets`), requestMetadata},
	{http.MethodPost, routePattern(`/secrets/create`), requestEngineObserved},
	{http.MethodDelete, routePattern(`/secrets/[^/]+`), requestEngineObserved},
	{http.MethodGet, routePattern(`/secrets/[^/]+`), requestMetadata},
	{http.MethodPost, routePattern(`/secrets/[^/]+/update`), requestEngineObserved},
	{http.MethodGet, routePattern(`/configs`), requestMetadata},
	{http.MethodPost, routePattern(`/configs/create`), requestEngineObserved},
	{http.MethodDelete, routePattern(`/configs/[^/]+`), requestEngineObserved},
	{http.MethodGet, routePattern(`/configs/[^/]+`), requestMetadata},
	{http.MethodPost, routePattern(`/configs/[^/]+/update`), requestEngineObserved},
	// plugin
	{http.MethodGet, routePattern(`/plugins`), requestMetadata},
	{http.MethodGet, routePattern(`/plugins/.*/json`), requestMetadata},
	{http.MethodGet, routePattern(`/plugins/privileges`), requestBound},
	{http.MethodDelete, routePattern(`/plugins/.*`), requestEngineObserved},
	{http.MethodPost, routePattern(`/plugins/.*/enable`), requestEngineObserved},
	{http.MethodPost, routePattern(`/plugins/.*/disable`), requestEngineObserved},
	{http.MethodPost, routePattern(`/plugins/pull`), requestEngineObserved},
	{http.MethodPost, routePattern(`/plugins/.*/push`), requestBound},
	{http.MethodPost, routePattern(`/plugins/.*/upgrade`), requestEngineObserved},
	{http.MethodPost, routePattern(`/plugins/.*/set`), requestEngineObserved},
	{http.MethodPost, routePattern(`/plugins/create`), requestEngineObserved},
	// distribution
	{http.MethodGet, routePattern(`/distribution/.*/json`), requestBound},
	// network
	{http.MethodGet, routePattern(`/networks`), requestMetadata},
	{http.MethodGet, routePattern(`/networks/`), requestMetadata},
	{http.MethodGet, routePattern(`/networks/.+`), requestMetadata},
	{http.MethodPost, routePattern(`/networks/create`), requestEngineObserved},
	{http.MethodPost, routePattern(`/networks/.*/connect`), requestEngineObserved},
	{http.MethodPost, routePattern(`/networks/.*/disconnect`), requestEngineObserved},
	{http.MethodPost, routePattern(`/networks/prune`), requestEngineObserved},
	{http.MethodDelete, routePattern(`/networks/.*`), requestEngineObserved},
	// debug
	{http.MethodGet, routePattern(`/debug/vars`), requestMetadata},
	{http.MethodGet, routePattern(`/debug/pprof/`), requestMetadata},
	{http.MethodGet, routePattern(`/debug/pprof/cmdline`), requestMetadata},
	{http.MethodGet, routePattern(`/debug/pprof/profile`), requestBound},
	{http.MethodGet, routePattern(`/debug/pprof/symbol`), requestMetadata},
	{http.MethodGet, routePattern(`/debug/pprof/trace`), requestBound},
	{http.MethodGet, routePattern(`/debug/pprof/[^/]+`), requestBound},
	// grpc
	{http.MethodPost, routePattern(`/grpc`), requestEngineObserved},
}

func routePattern(pattern string) *regexp.Regexp {
	return regexp.MustCompile("^(" + pattern + ")$")
}

func classifyRequest(r *http.Request) requestClass {
	route := r.URL.Path
	if strings.HasPrefix(route, "/v1.") {
		var ok bool

		_, route, ok = splitAPIVersion(route)
		if !ok {
			return requestUnknown
		}
	}

	if r.URL.RawPath != "" || r.URL.Opaque != "" || !strings.HasPrefix(route, "/") {
		return requestUnknown
	}

	if route != "/" && path.Clean(route) != strings.TrimSuffix(route, "/") {
		return requestUnknown
	}

	if r.ProtoMajor != 1 || !knownRequestTransport(r, route) {
		return requestUnknown
	}

	for _, entry := range requestRoutes {
		if entry.method == r.Method && entry.path.MatchString(route) {
			return entry.class
		}
	}

	return requestUnknown
}

func knownRequestTransport(r *http.Request, route string) bool {
	upgrade := r.Header.Get("Upgrade")
	if upgrade == "" {
		return true
	}

	if !isUpgradeRequest(r) {
		return false
	}

	switch {
	case r.Method == http.MethodPost && (route == "/session" || route == "/grpc"):
		return upgrade == "h2c"
	case r.Method == http.MethodPost && strings.HasPrefix(route, "/containers/") && strings.HasSuffix(route, "/attach"),
		r.Method == http.MethodPost && strings.HasPrefix(route, "/exec/") && strings.HasSuffix(route, "/start"):
		return strings.EqualFold(upgrade, "tcp")
	case r.Method == http.MethodGet &&
		strings.HasPrefix(route, "/containers/") && strings.HasSuffix(route, "/attach/ws"):
		return strings.EqualFold(upgrade, "websocket")
	default:
		return false
	}
}

func (o *activityObserver) beginRequest(class requestClass) (release func(), admitted bool) {
	o.mu.Lock()
	defer o.mu.Unlock()

	if o.gate.committed {
		return nil, false
	}

	if class == requestMetadata {
		return func() {}, true
	}

	o.gate = proxyGate{}
	o.requests++
	o.sequence++

	if class == requestUnknown {
		o.unknown++
	}

	return func() {
		o.mu.Lock()
		defer o.mu.Unlock()

		o.requests--
		o.sequence++

		if class == requestUnknown {
			o.unknown--
		}
	}, true
}
