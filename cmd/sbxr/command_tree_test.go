package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/local/paths"
)

const (
	testCredentialFile     = "file"
	testCredentialKeychain = "keychain"
	testHostCommand        = "host"
	testHostName           = "dev"
	testPlainCobra         = "SBXR_PLAIN_COBRA=1"
	testProtocolTCP        = "tcp"
	testTermDumb           = "TERM=dumb"
)

func TestCommandTree(t *testing.T) {
	t.Parallel()

	dirs := paths.Dirs{
		Config:  "/config",
		State:   "/state",
		Cache:   "/cache",
		Runtime: "/runtime",
	}
	deps := &commandDeps{
		input:       bytes.NewReader(nil),
		output:      &bytes.Buffer{},
		errorOutput: &bytes.Buffer{},
		environ:     []string{testTermDumb},
		dirs:        &dirs,
		client:      nil,
		installer:   nil,
	}

	root, _ := newRootCommand(deps)

	names := make([]string, 0, len(root.Commands()))
	for _, command := range root.Commands() {
		names = append(names, command.Name())
	}

	want := []string{
		"ca",
		"config",
		"cred",
		"daemon",
		"doctor",
		"egress",
		"env",
		"guest",
		testHostCommand,
		"init",
	}
	for _, name := range want {
		if !slices.Contains(names, name) {
			t.Errorf("root commands = %v, want %q", names, name)
		}
	}

	if root.PersistentFlags().Lookup("json") == nil {
		t.Error("root is missing persistent --json")
	}

	if root.PersistentFlags().Lookup("yes") == nil {
		t.Error("root is missing persistent --yes")
	}

	flagCases := []struct {
		path string
		flag string
	}{
		{path: testHostCommand + " status", flag: testHostCommand},
		{path: testHostCommand + " remove", flag: testHostCommand},
		{path: "env", flag: testHostCommand},
		{path: "config edit", flag: "editor"},
		{path: "config fmt", flag: "check"},
		{path: "config show", flag: "effective"},
		{path: "egress list", flag: testHostCommand},
		{path: "egress allow", flag: "dry-run"},
		{path: "egress allow", flag: "last"},
		{path: "egress denied", flag: "follow"},
	}
	for _, testCase := range flagCases {
		command, _, err := root.Find(strings.Fields(testCase.path))
		if err != nil {
			t.Fatalf("find %q: %v", testCase.path, err)
		}

		if command.Flags().Lookup(testCase.flag) == nil {
			t.Errorf("%s is missing --%s", testCase.path, testCase.flag)
		}
	}
}

func TestJSONError(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer

	err := runCommand(t.Context(), []string{"--json", "--unknown"}, &commandDeps{
		input:       bytes.NewReader(nil),
		output:      &stdout,
		errorOutput: &stderr,
		environ:     []string{testTermDumb, testPlainCobra},
		dirs:        nil,
		client:      nil,
		installer:   nil,
	})
	if err == nil {
		t.Fatal("runCommand() error = nil, want usage error")
	}

	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}

	const want = `{"error":{"code":"usage","message":"parse flags: unknown flag: --unknown"}}` + "\n"
	if got := stderr.String(); got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
}

func TestJSONUnknownCommandError(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer

	err := runCommand(t.Context(), []string{"unknown", "--json"}, &commandDeps{
		input:       bytes.NewReader(nil),
		output:      &stdout,
		errorOutput: &stderr,
		environ:     []string{testTermDumb, testPlainCobra},
		dirs:        nil,
		client:      nil,
		installer:   nil,
	})
	if err == nil {
		t.Fatal("runCommand() error = nil, want usage error")
	}

	if got := stderr.String(); !strings.Contains(got, `"code":"usage"`) {
		t.Errorf("stderr = %q, want JSON usage error", got)
	}
}
