package dockerproxy

import (
	"net/http"
	"strings"
)

const (
	containerCreatePath = "/containers/create"
	containerPathPrefix = "/containers/"
)

func splitAPIVersion(path string) (string, string, bool) {
	if !strings.HasPrefix(path, "/v") {
		return "", path, true
	}

	version, remainder, ok := strings.Cut(path[1:], "/")
	if !ok || !strings.HasPrefix(version, "v1.") {
		return "", "", false
	}

	minor := strings.TrimPrefix(version, "v1.")
	if minor == "" {
		return "", "", false
	}

	for _, digit := range minor {
		if digit < '0' || digit > '9' {
			return "", "", false
		}
	}

	return "/" + version, "/" + remainder, true
}

func createRoute(request *http.Request) (string, bool) {
	if request.Method != http.MethodPost {
		return "", false
	}

	version, path, ok := splitAPIVersion(request.URL.Path)
	if !ok || path != containerCreatePath {
		return "", false
	}

	return version, true
}

func deleteRoute(request *http.Request) (string, string, bool) {
	if request.Method != http.MethodDelete {
		return "", "", false
	}

	version, path, ok := splitAPIVersion(request.URL.Path)
	if !ok || !strings.HasPrefix(path, containerPathPrefix) {
		return "", "", false
	}

	container := strings.TrimPrefix(path, containerPathPrefix)
	if container == "" || strings.Contains(container, "/") {
		return "", "", false
	}

	return version, container, true
}

func isUpgradeRequest(request *http.Request) bool {
	if request.Header.Get("Upgrade") == "" {
		return false
	}

	for token := range strings.SplitSeq(request.Header.Get("Connection"), ",") {
		if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
			return true
		}
	}

	return false
}
