package main

import (
	"bytes"
	"errors"
	"runtime/debug"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{nil, {"--help"}, {"host", "--help"}} {
		var stdout, stderr bytes.Buffer
		if err := run(args, &stdout, &stderr); err != nil {
			t.Fatal(err)
		}

		if !strings.Contains(stdout.String(), "host") {
			t.Fatalf("missing host help for %v: %s", args, stdout.String())
		}
	}

	for _, flag := range []string{"-version", "--version"} {
		var stdout, stderr bytes.Buffer
		if err := run([]string{flag}, &stdout, &stderr); err != nil {
			t.Fatal(err)
		}

		if stdout.String() != "dev\n" {
			t.Fatalf("unexpected version %q", stdout.String())
		}
	}

	for _, args := range [][]string{{"--unknown"}, {"unknown"}, {"host", "create"}} {
		var stdout, stderr bytes.Buffer
		if err := run(args, &stdout, &stderr); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}

func TestExitCode(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		err        error
		want       int
		wantStderr string
	}{
		{name: "success", err: nil, want: 0, wantStderr: ""},
		{name: "usage", err: errUsage, want: 2, wantStderr: ""},
		{name: "wrapped usage", err: errors.Join(errUsage, errors.New("bad flag")), want: 2, wantStderr: ""},
		{name: "failure", err: errors.New("boom"), want: 1, wantStderr: "sbxr: boom\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var stderr bytes.Buffer

			if got := exitCode(tt.err, &stderr); got != tt.want {
				t.Errorf("exitCode(%v) = %d, want %d", tt.err, got, tt.want)
			}

			if got := stderr.String(); got != tt.wantStderr {
				t.Errorf("exitCode(%v) stderr = %q, want %q", tt.err, got, tt.wantStderr)
			}
		})
	}
}

func TestResolveVersion(t *testing.T) {
	t.Parallel()

	const devVersion = "dev"

	withVersion := func(v string) *debug.BuildInfo {
		return &debug.BuildInfo{
			GoVersion: "",
			Path:      "",
			Main: debug.Module{
				Path:    "",
				Version: v,
				Sum:     "",
				Replace: nil,
			},
			Deps:     nil,
			Settings: nil,
		}
	}

	tests := []struct {
		name   string
		linked string
		info   *debug.BuildInfo
		want   string
	}{
		{name: "goreleaser version wins", linked: "1.2.3", info: withVersion("v9.9.9"), want: "1.2.3"},
		{name: "go install version", linked: devVersion, info: withVersion("v1.4.0"), want: "v1.4.0"},
		{name: "local build", linked: devVersion, info: withVersion("(devel)"), want: devVersion},
		{name: "empty module version", linked: devVersion, info: withVersion(""), want: devVersion},
		{name: "no build info", linked: devVersion, info: nil, want: devVersion},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := resolveVersion(tt.linked, tt.info); got != tt.want {
				t.Errorf("resolveVersion(%q, %v) = %q, want %q", tt.linked, tt.info, got, tt.want)
			}
		})
	}
}
