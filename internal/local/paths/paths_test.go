package paths

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testDarwin = "darwin"
	testLinux  = "linux"
)

func TestResolve(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		goos string
		env  map[string]string
		want Dirs
	}{
		{
			name: "Darwin defaults",
			goos: testDarwin,
			env:  map[string]string{},
			want: Dirs{
				Config:  "/Users/test/.config/sbxr",
				State:   "/Users/test/.local/state/sbxr",
				Cache:   "/Users/test/.cache/sbxr",
				Runtime: "/Users/test/.sbxr/run",
			},
		},
		{
			name: "Linux XDG",
			goos: testLinux,
			env: map[string]string{
				"XDG_CONFIG_HOME": "/cfg",
				"XDG_STATE_HOME":  "/state",
				"XDG_CACHE_HOME":  "/cache",
				"XDG_RUNTIME_DIR": "/run/user/1000",
			},
			want: Dirs{
				Config:  "/cfg/sbxr",
				State:   "/state/sbxr",
				Cache:   "/cache/sbxr",
				Runtime: "/run/user/1000/sbxr",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := resolve("/Users/test", tt.goos, func(name string) (string, bool) {
				value, ok := tt.env[name]
				return value, ok
			})
			if err != nil {
				t.Fatal(err)
			}

			if got != tt.want {
				t.Errorf("resolve() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestResolveRejectsInvalidEnvironment(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		goos string
		env  map[string]string
	}{
		{name: "relative XDG path", goos: testDarwin, env: map[string]string{"XDG_CONFIG_HOME": "config"}},
		{name: "missing Linux runtime", goos: testLinux, env: map[string]string{}},
		{name: "relative Linux runtime", goos: testLinux, env: map[string]string{"XDG_RUNTIME_DIR": "run"}},
		{name: "unsupported OS", goos: "windows", env: map[string]string{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := resolve("/home/test", tt.goos, func(name string) (string, bool) {
				value, ok := tt.env[name]
				return value, ok
			})
			if err == nil {
				t.Fatal("resolve() succeeded, want error")
			}
		})
	}
}

func TestExpandHome(t *testing.T) {
	t.Parallel()

	tests := []struct {
		input   string
		want    string
		wantErr bool
	}{
		{input: "~", want: "/home/test"},
		{input: "~/work", want: "/home/test/work"},
		{input: "$HOME/work", want: "$HOME/work"},
		{input: "/work/~", want: "/work/~"},
		{input: "~other/work", wantErr: true},
	}

	for _, tt := range tests {
		got, err := ExpandHome(tt.input, "/home/test")
		if tt.wantErr {
			if err == nil {
				t.Errorf("ExpandHome(%q) succeeded, want error", tt.input)
			}

			continue
		}

		if err != nil {
			t.Errorf("ExpandHome(%q): %v", tt.input, err)
			continue
		}

		if got != tt.want {
			t.Errorf("ExpandHome(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestEnsureRuntime(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "runtime")
	if err := EnsureRuntime(path); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	if got := info.Mode().Perm(); got != 0o700 {
		t.Errorf("mode = %04o, want 0700", got)
	}
}

func TestEnsureRuntimeRejectsUnsafeMode(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "runtime")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}

	err := EnsureRuntime(path)
	if err == nil {
		t.Fatal("EnsureRuntime() succeeded, want error")
	}

	if !strings.Contains(err.Error(), "chmod 700") {
		t.Errorf("error = %q, want chmod fix", err)
	}
}

func TestCheckSocketPath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		goos    string
		length  int
		wantErr bool
	}{
		{name: "Darwin maximum", goos: testDarwin, length: 103},
		{name: "Darwin too long", goos: testDarwin, length: 104, wantErr: true},
		{name: "Linux maximum", goos: testLinux, length: 107},
		{name: "Linux too long", goos: testLinux, length: 108, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := checkSocketPath(tt.goos, strings.Repeat("x", tt.length))
			if tt.wantErr && err == nil {
				t.Fatal("checkSocketPath() succeeded, want error")
			}

			if !tt.wantErr && err != nil {
				t.Fatal(err)
			}
		})
	}
}
