package dockerproxy

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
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
		if ok {
			if err := checkBindSource(source); err != nil {
				return err
			}
		}
	}

	for _, mount := range request.HostConfig.Mounts {
		if strings.EqualFold(mount.Type, "bind") {
			if err := checkBindSource(mount.Source); err != nil {
				return err
			}
		}
	}

	return nil
}

func checkBindSource(source string) error {
	if !path.IsAbs(source) {
		return nil
	}

	if privateBindSource(source) {
		return errors.New("ContainerCreate bind source overlaps the private guest runtime")
	}

	resolved, err := resolveBindSource(source)
	if err != nil {
		return fmt.Errorf("resolve ContainerCreate bind source: %w", err)
	}

	if privateBindSource(resolved) {
		return errors.New("ContainerCreate bind source overlaps the private guest runtime")
	}

	return nil
}

// Legacy binds can create missing directories. Resolve their nearest existing ancestor.
func resolveBindSource(source string) (string, error) {
	current, suffix := source, ""
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			return filepath.Join(resolved, suffix), nil
		}

		if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("resolve existing bind path: %w", err)
		}

		if _, statErr := os.Lstat(current); !errors.Is(statErr, fs.ErrNotExist) {
			return "", fmt.Errorf("bind path has unresolved link: %w", err)
		}

		if strings.Contains("/"+current+"/", "/../") {
			return "", errors.New("missing bind ancestor before parent traversal")
		}

		suffix = filepath.Join(filepath.Base(current), suffix)
		current = filepath.Dir(current)
	}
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
