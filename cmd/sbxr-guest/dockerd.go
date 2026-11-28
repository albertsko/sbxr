package main

import (
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"syscall"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	dockerdExecutable = "/usr/bin/dockerd"
	kernelCmdlinePath = "/proc/cmdline"
)

func runDockerd() error {
	data, err := os.ReadFile(kernelCmdlinePath)
	if err != nil {
		return fmt.Errorf("read kernel command line: %w", err)
	}

	arguments, err := dockerdArguments(string(data))
	if err != nil {
		return err
	}

	if err := syscall.Exec(dockerdExecutable, arguments, os.Environ()); err != nil {
		return fmt.Errorf("execute dockerd: %w", err)
	}

	return nil
}

func dockerdArguments(cmdline string) ([]string, error) {
	arguments := []string{
		dockerdExecutable,
		"-H",
		"fd://",
		"--containerd=/run/containerd/containerd.sock",
	}

	registryMirrors, err := registryMirrorsFromCmdline(cmdline)
	if err != nil {
		return nil, err
	}

	for _, mirror := range registryMirrors {
		parsed, err := url.Parse(mirror)
		if err != nil ||
			parsed.Host == "" ||
			parsed.User != nil ||
			parsed.Scheme != "http" && parsed.Scheme != "https" {
			return nil, fmt.Errorf("invalid registry mirror %q in kernel command line", mirror)
		}

		arguments = append(arguments, "--registry-mirror="+mirror)
		if parsed.Scheme == "http" {
			arguments = append(arguments, "--insecure-registry="+parsed.Host)
		}
	}

	return arguments, nil
}

func registryMirrorsFromCmdline(cmdline string) ([]string, error) {
	prefix := guestapi.RegistryMirrorsKernelArgument + "="
	encoded := ""

	for argument := range strings.FieldsSeq(cmdline) {
		if !strings.HasPrefix(argument, prefix) {
			continue
		}

		if encoded != "" {
			return nil, errors.New("kernel command line contains registry mirrors more than once")
		}

		encoded = strings.TrimPrefix(argument, prefix)
		if encoded == "" {
			return nil, errors.New("kernel command line registry mirrors are empty")
		}
	}

	if encoded == "" {
		return nil, nil
	}

	data, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("decode kernel command line registry mirrors: %w", err)
	}

	var mirrors []string
	if err := json.Unmarshal(data, &mirrors); err != nil {
		return nil, fmt.Errorf("decode kernel command line registry mirrors: %w", err)
	}

	return mirrors, nil
}
