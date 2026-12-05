// Package kernel validates and describes guest kernel build artifacts.
package kernel

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	archARM64 = "arm64"
	archAMD64 = "amd64"
)

// CheckConfig checks resolved Kconfig values against the common and architecture fragments.
func CheckConfig(arch string, finalConfig []byte, fragments fs.FS) error {
	if arch != archARM64 && arch != archAMD64 {
		return fmt.Errorf("unknown architecture: %s", arch)
	}

	required := make(map[string]string)

	for _, name := range []string{"common.config", arch + ".config"} {
		data, err := fs.ReadFile(fragments, name)
		if err != nil {
			return fmt.Errorf("read fragment: %w", err)
		}

		values, err := parseConfig(data)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}

		maps.Copy(required, values)
	}

	actual, err := parseConfig(finalConfig)
	if err != nil {
		return err
	}

	var failures []error

	for _, name := range slices.Sorted(maps.Keys(required)) {
		value, found := actual[name]
		if !found {
			value = "n" // Kconfig omits invisible disabled options.
		}

		if value != required[name] {
			if !found {
				value = "<absent>"
			}

			failures = append(failures, fmt.Errorf("%s: expected %s, got %s", name, required[name], value))
		}
	}

	for _, name := range slices.Sorted(maps.Keys(actual)) {
		if actual[name] == "m" {
			failures = append(failures, fmt.Errorf("%s: module not allowed", name))
		}

		switch name {
		case "CONFIG_TSI", "CONFIG_ARM64_ACTLR_STATE", "CONFIG_ARM64_MEMORY_MODEL_CONTROL", "CONFIG_CAN_VIRTIO_CAN":
			failures = append(failures, fmt.Errorf("%s: fork-only symbol not allowed", name))
		}
	}

	return errors.Join(failures...)
}

func parseConfig(data []byte) (map[string]string, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("invalid UTF-8 config text")
	}

	assignment := regexp.MustCompile(`^(CONFIG_[A-Za-z0-9_]+)=(.+)$`)
	disabled := regexp.MustCompile(`^# (CONFIG_[A-Za-z0-9_]+) is not set$`)
	values := make(map[string]string)

	text := strings.ReplaceAll(string(data), "\r\n", "\n")

	text = strings.Map(func(r rune) rune {
		switch r {
		case '\r', '\v', '\f', '\x1c', '\x1d', '\x1e', '\u0085', '\u2028', '\u2029':
			return '\n'
		default:
			return r
		}
	}, text)
	for index, line := range strings.Split(text, "\n") {
		match := assignment.FindStringSubmatch(line)
		if match == nil {
			match = disabled.FindStringSubmatch(line)
			if match != nil {
				match = append(match, "n")
			}
		}

		if match == nil {
			if line == "" || strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "# CONFIG_") {
				continue
			}

			return nil, fmt.Errorf("line %d: invalid config line: %s", index+1, line)
		}

		if _, exists := values[match[1]]; exists {
			return nil, fmt.Errorf("line %d: duplicate %s", index+1, match[1])
		}

		values[match[1]] = match[2]
	}

	return values, nil
}
