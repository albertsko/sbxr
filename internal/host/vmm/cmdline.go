package vmm

import (
	"errors"
	"fmt"
	"strings"
)

type kernelArgument struct {
	raw   string
	value string
}

var requiredKernelArguments = []string{
	"console=hvc0",
	"rdinit=/init",
	"panic=-1",
}

// BuildCmdline adds the required image boot arguments to extra.
func BuildCmdline(extra string) (string, error) {
	arguments, err := parseKernelArguments(extra)
	if err != nil {
		return "", err
	}

	required := make(map[string]string, len(requiredKernelArguments))
	for _, argument := range requiredKernelArguments {
		key, _, _ := strings.Cut(argument, "=")
		required[key] = argument
	}

	filtered := make([]string, 0, len(requiredKernelArguments)+len(arguments))
	filtered = append(filtered, requiredKernelArguments...)

	for _, argument := range arguments {
		key, _, hasValue := strings.Cut(argument.value, "=")

		want, reserved := required[key]
		if !reserved {
			filtered = append(filtered, argument.raw)
			continue
		}

		if !hasValue || argument.value != want {
			return "", fmt.Errorf("kernel argument %q conflicts with required %q", argument.value, want)
		}
	}

	return strings.Join(filtered, " "), nil
}

func parseKernelArguments(cmdline string) ([]kernelArgument, error) {
	var arguments []kernelArgument

	for offset := 0; offset < len(cmdline); {
		for offset < len(cmdline) && isKernelWhitespace(cmdline[offset]) {
			offset++
		}

		if offset == len(cmdline) {
			break
		}

		start := offset

		var value strings.Builder

		quoted := false

		for offset < len(cmdline) {
			character := cmdline[offset]
			if !quoted && isKernelWhitespace(character) {
				break
			}

			switch character {
			case '"':
				quoted = !quoted
				offset++
			case '\\':
				if offset+1 == len(cmdline) {
					return nil, errors.New("kernel command line ends with an escape")
				}

				value.WriteByte(cmdline[offset+1])
				offset += 2
			default:
				value.WriteByte(character)

				offset++
			}
		}

		if quoted {
			return nil, errors.New("kernel command line has an unterminated quote")
		}

		arguments = append(arguments, kernelArgument{
			raw:   cmdline[start:offset],
			value: value.String(),
		})
	}

	return arguments, nil
}

func isKernelWhitespace(character byte) bool {
	switch character {
	case ' ', '\t', '\n', '\r':
		return true
	default:
		return false
	}
}
