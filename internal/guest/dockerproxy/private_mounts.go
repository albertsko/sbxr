package dockerproxy

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"path"
	"strings"
)

func rejectPrivateBindSources(body []byte) error {
	var request struct {
		HostConfig struct {
			Binds  []string
			Mounts []struct {
				Type   string
				Source string
			}
		}
	}
	if err := json.Unmarshal(body, &request, json.MatchCaseInsensitiveNames(true)); err != nil {
		return fmt.Errorf("decode ContainerCreate mounts: %w", err)
	}

	for _, bind := range request.HostConfig.Binds {
		source, _, ok := strings.Cut(bind, ":")
		if ok && privateBindSource(source) {
			return errors.New("ContainerCreate bind source overlaps the private guest runtime")
		}
	}

	for _, mount := range request.HostConfig.Mounts {
		if strings.EqualFold(mount.Type, "bind") && privateBindSource(mount.Source) {
			return errors.New("ContainerCreate bind source overlaps the private guest runtime")
		}
	}

	return nil
}

// This check covers explicit bind sources, not exclusive access to dockerd.
func privateBindSource(source string) bool {
	if !path.IsAbs(source) {
		return false
	}

	source = path.Clean(source)
	for _, runtimeDir := range []string{"/run/sbxr", "/var/run/sbxr"} {
		if source == "/" || source == runtimeDir ||
			strings.HasPrefix(runtimeDir, source+"/") || strings.HasPrefix(source, runtimeDir+"/") {
			return true
		}
	}

	return false
}
