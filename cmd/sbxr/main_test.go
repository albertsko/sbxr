package main

import (
	"bytes"
	"errors"
	"runtime/debug"
	"strings"
	"testing"

	localcli "github.com/albertsko/sbxr/internal/local/cli"
	"github.com/albertsko/sbxr/internal/local/jsonrpc"
	"github.com/albertsko/sbxr/internal/proto/api"
)

func TestRun(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		args       []string
		wantStdout string
		wantStderr string
		wantErr    error
	}{
		{name: "root help", args: nil, wantStdout: "Run Docker in isolated host VMs", wantStderr: "", wantErr: nil},
		{name: "version", args: []string{"--version"}, wantStdout: version, wantStderr: "", wantErr: nil},
		{
			name:       "help",
			args:       []string{"--help"},
			wantStdout: "Run Docker in isolated host VMs",
			wantStderr: "",
			wantErr:    nil,
		},
		{name: "unknown flag", args: []string{"--nope"}, wantStdout: "", wantStderr: "unknown flag", wantErr: errUsage},
		{
			name:       "extra argument",
			args:       []string{"extra"},
			wantStdout: "",
			wantStderr: "unexpected argument",
			wantErr:    errUsage,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			err := run(tt.args, &stdout, &stderr)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("run(%q) error = %v, want %v", tt.args, err, tt.wantErr)
			}

			if got := stdout.String(); !strings.Contains(got, tt.wantStdout) {
				t.Errorf("run(%q) stdout = %q, want it to contain %q", tt.args, got, tt.wantStdout)
			}

			gotStderr := stderr.String()
			if tt.wantStderr == "" && gotStderr != "" {
				t.Errorf("run(%q) stderr = %q, want it empty", tt.args, gotStderr)
			}

			if !strings.Contains(gotStderr, tt.wantStderr) {
				t.Errorf("run(%q) stderr = %q, want it to contain %q", tt.args, gotStderr, tt.wantStderr)
			}
		})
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
		{name: "usage", err: errUsage, want: 64, wantStderr: ""},
		{name: "wrapped usage", err: errors.Join(errUsage, errors.New("bad flag")), want: 64, wantStderr: ""},
		{
			name:       "config invalid",
			err:        localcli.NewError(api.ErrorCodeConfigInvalid, "bad config"),
			want:       65,
			wantStderr: "sbxr: bad config\n",
		},
		{
			name: "JSON-RPC not found",
			err: &jsonrpc.Error{
				Code:    jsonrpc.ErrorInternal,
				Message: "missing",
				Data:    jsonrpc.ErrorData{Code: api.ErrorCodeNotFound},
			},
			want:       66,
			wantStderr: "sbxr: missing\n",
		},
		{
			name:       "daemon unreachable",
			err:        localcli.NewError(api.ErrorCodeDaemonUnreachable, "offline"),
			want:       69,
			wantStderr: "sbxr: offline\n",
		},
		{name: "failure", err: errors.New("boom"), want: 70, wantStderr: "sbxr: boom\n"},
		{
			name:       "conflict",
			err:        localcli.NewError(api.ErrorCodeConflict, "exists"),
			want:       73,
			wantStderr: "sbxr: exists\n",
		},
		{
			name:       "policy denied",
			err:        localcli.NewError(api.ErrorCodePolicyDenied, "denied"),
			want:       77,
			wantStderr: "sbxr: denied\n",
		},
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
