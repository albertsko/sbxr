package main

import (
	"encoding/base64"
	"encoding/json/v2"
	"slices"
	"testing"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestDockerdArgumentsConfigureRegistryMirrors(t *testing.T) {
	t.Parallel()

	mirrors := []string{
		"https://mirror.example.com",
		"http://192.0.2.10:5000",
		"http://[2001:db8::10]:5001",
	}

	data, err := json.Marshal(mirrors)
	if err != nil {
		t.Fatal(err)
	}

	cmdline := "console=hvc0 " +
		guestapi.RegistryMirrorsKernelArgument + "=" +
		base64.RawURLEncoding.EncodeToString(data)

	got, err := dockerdArguments(cmdline)
	if err != nil {
		t.Fatal(err)
	}

	want := []string{
		dockerdExecutable,
		"-H",
		"fd://",
		"--containerd=/run/containerd/containerd.sock",
		"--registry-mirror=https://mirror.example.com",
		"--registry-mirror=http://192.0.2.10:5000",
		"--insecure-registry=192.0.2.10:5000",
		"--registry-mirror=http://[2001:db8::10]:5001",
		"--insecure-registry=[2001:db8::10]:5001",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("dockerdArguments() = %#v, want %#v", got, want)
	}
}

func TestDockerdArgumentsWithoutRegistryMirrors(t *testing.T) {
	t.Parallel()

	got, err := dockerdArguments("console=hvc0")
	if err != nil {
		t.Fatal(err)
	}

	want := []string{
		dockerdExecutable,
		"-H",
		"fd://",
		"--containerd=/run/containerd/containerd.sock",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("dockerdArguments() = %#v, want %#v", got, want)
	}
}

func TestDockerdArgumentsRejectInvalidRegistryMirrors(t *testing.T) {
	t.Parallel()

	data, err := json.Marshal([]string{"ftp://192.0.2.10:5000"})
	if err != nil {
		t.Fatal(err)
	}

	cmdline := guestapi.RegistryMirrorsKernelArgument + "=" +
		base64.RawURLEncoding.EncodeToString(data)

	if _, err := dockerdArguments(cmdline); err == nil {
		t.Fatal("dockerdArguments() accepted an unsupported registry mirror")
	}
}
