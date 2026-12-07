package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	secretInputValue = "value"
	secretDarwin     = "darwin"
)

func TestSecretCommands(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer
	if err := run([]string{"secret", "-h"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}

	for _, word := range []string{"set", "ls", "rm"} {
		if !strings.Contains(out.String(), word) {
			t.Fatalf("missing command %s", word)
		}
	}
}

func TestSecretInput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, input, want string
		invalid           bool
	}{
		{"EOF", secretInputValue, secretInputValue, false},
		{"LF", "value\n", secretInputValue, false},
		{"CRLF", "value\r\n", secretInputValue, false},
		{"spaces", " value \n", " value ", false},
		{"max", strings.Repeat("x", 16384) + "\r\n", strings.Repeat("x", 16384), false},
		{"empty", "", "", true},
		{"empty-line", "\n", "", true},
		{"large", strings.Repeat("x", 16385), "", true},
		{"two-lines", "secret-marker\n\n", "", true},
		{"CR", "secret-marker\r", "", true},
		{"TAB", "secret-marker\t", "", true},
		{"NUL", "secret-marker\x00", "", true},
		{"DEL", "secret-marker\x7f", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := readSecretInput(strings.NewReader(tt.input))
			if (err != nil) != tt.invalid {
				t.Fatalf("error = %v, invalid = %v", err, tt.invalid)
			}

			if err != nil {
				if strings.Contains(err.Error(), "secret-marker") {
					t.Fatal("error exposed value")
				}

				return
			}

			if string(got) != tt.want {
				t.Fatal("input changed")
			}
		})
	}
}

func TestSecretPackagedCLI(t *testing.T) {
	t.Parallel()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	//nolint:usetesting // Helper integrity requires a trusted parent outside the shared temporary directory.
	root, err := os.MkdirTemp(home, ".sbxr-cli-secrets-")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { os.RemoveAll(root) })

	executable := filepath.Join(root, "bin", "sbxr")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", executable, "./cmd/sbxr")

	build.Dir = "../.."
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v: %s", err, output)
	}

	helper := filepath.Join(root, "libexec", "sbxr", "sbxr-keychain-helper")
	if runtime.GOOS == secretDarwin {
		install := exec.CommandContext(t.Context(), "../../tasks/keychain-helper", helper)
		if output, err := install.CombinedOutput(); err != nil {
			t.Fatalf("install helper: %v: %s", err, output)
		}
	}

	state := filepath.Join(root, "state")
	env := append(os.Environ(), "XDG_STATE_HOME="+state, "HOME="+root, "XDG_RUNTIME_DIR="+filepath.Join(root, "run"))
	alpha := "a-" + strings.ToLower(rand.Text())
	beta := "b-" + strings.ToLower(rand.Text())

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		for _, name := range []string{alpha, beta} {
			command := exec.CommandContext(ctx, executable, "secret", "rm", name)

			command.Env = env
			if output, err := command.CombinedOutput(); err != nil {
				t.Errorf("cleanup owned name: %v: %s", err, output)
			}
		}
	})

	invoke := func(input string, args ...string) string {
		t.Helper()
		command := exec.CommandContext(t.Context(), executable, append([]string{"secret"}, args...)...)
		command.Env = env
		command.Stdin = strings.NewReader(input)

		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("secret command: %v: %s", err, output)
		}

		if bytes.Contains(output, []byte("distinctive-secret-marker")) {
			t.Fatal("CLI exposed a secret")
		}

		return string(output)
	}
	for _, value := range []string{"first", "distinctive-secret-marker"} {
		if got := invoke(value+"\r\n", "set", beta); got != "" {
			t.Fatalf("mutation output: %q", got)
		}
	}

	invoke(" another \n", "set", alpha)

	want := alpha + "\n" + beta + "\n"
	if got := invoke("", "ls"); got != want {
		t.Fatalf("list = %q, want %q", got, want)
	}

	var names []string
	if err := json.Unmarshal(
		[]byte(invoke("", "ls", "--json")),
		&names,
	); err != nil || len(names) != 2 || names[0] != alpha ||
		names[1] != beta {
		t.Fatal("invalid JSON list")
	}

	var got []byte

	if runtime.GOOS == secretDarwin {
		request, _ := json.Marshal(
			map[string]string{"operation": "read", "service": "dev.sbxr.secrets", "account": beta},
		)
		command := exec.CommandContext(t.Context(), helper)
		command.Stdin = bytes.NewReader(request)

		output, err := command.Output()
		if err != nil {
			t.Fatal(err)
		}

		var response struct {
			Value []byte `json:"value"`
			Code  string `json:"code"`
		}
		if err := json.Unmarshal(output, &response); err != nil || response.Code != "" {
			t.Fatalf("read packaged helper: %v", err)
		}

		got = response.Value

		index, err := os.ReadFile(filepath.Join(state, "sbxr", "secrets.json"))
		if err != nil || bytes.Contains(index, []byte("distinctive-secret-marker")) {
			t.Fatal("index exposed value")
		}
	} else {
		got, err = os.ReadFile(filepath.Join(state, "sbxr", "secrets", beta))
		if err != nil {
			t.Fatal(err)
		}
	}

	if string(got) != "distinctive-secret-marker" {
		t.Fatal("replacement failed")
	}

	for _, input := range []string{"", "distinctive-secret-marker\t", strings.Repeat("x", 16385)} {
		command := exec.CommandContext(t.Context(), executable, "secret", "set", beta)
		command.Env = env
		command.Stdin = strings.NewReader(input)

		output, err := command.CombinedOutput()
		if err == nil || bytes.Contains(output, []byte("distinctive-secret-marker")) {
			t.Fatal("invalid input accepted or exposed")
		}
	}

	invoke("", "rm", alpha)
	invoke("", "rm", beta)
	invoke("", "rm", beta)

	if got := invoke("", "ls", "--json"); got != "[]\n" {
		t.Fatalf("empty list = %q", got)
	}
}

func TestSecretInputBoundedStream(t *testing.T) {
	t.Parallel()

	input, err := os.Open("/dev/zero")
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()

	if _, err := readSecretInput(input); err == nil {
		t.Fatal("accepted endless control-byte input")
	}
}

func TestSecretInvalidNameBeforeInput(t *testing.T) {
	t.Parallel()

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()

	command := secretCommand()
	command.SetArgs([]string{"set", "INVALID"})
	command.SetIn(reader)
	command.SetOut(io.Discard)
	command.SetErr(io.Discard)

	result := make(chan error, 1)
	go func() { result <- command.ExecuteContext(t.Context()) }()

	select {
	case err := <-result:
		if err == nil || !strings.Contains(err.Error(), "secret name") {
			t.Fatalf("invalid name error: %v", err)
		}
	case <-time.After(time.Second):
		writer.Close()
		<-result
		t.Fatal("invalid name waited for standard input")
	}
}
