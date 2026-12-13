package main

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
)

func TestEvidence(t *testing.T) {
	t.Parallel()

	commit := strings.Repeat("a", 40)
	arm, amd := "sha256:"+strings.Repeat("1", 64), "sha256:"+strings.Repeat("2", 64)
	index := fmt.Sprintf(`{"schemaVersion":2,"manifests":[
	{"platform":{"architecture":"amd64","os":"linux"},"digest":%q},
	{"platform":{"architecture":"arm64","os":"linux"},"digest":%q}]}
`, amd, arm)
	docker := fmt.Sprintf("Docker index: sha256:%x\nDocker image: ", sha256.Sum256([]byte(index)))
	baseline := strings.Repeat("b", 64)
	mac, linux, hosted := strings.Repeat("c", 64), strings.Repeat("d", 64), strings.Repeat("e", 64)
	header := "Commit: " + commit + "\n"
	brew := "PASS: private Homebrew upgrade\n"

	const (
		build  = "acceptance-build.txt"
		local  = "acceptance-linux-arm64-full.txt"
		prefix = "acceptance-linux-amd64-"
		vm     = prefix + "vm.txt"
		image  = "index.json"
	)

	records := map[string]string{
		image: index,
		build: "Darwin arm64\n" + header + baseline + "  sbxr-baseline-darwin-arm64.tar.gz\n" + mac + "  sbxr-darwin-arm64.tar.gz\n" + docker + arm + "\n" + brew,
		local: "Linux 5.15.0 aarch64\nglibc 2.35\n" + header + baseline + "  bin/package/sbxr-baseline-linux-arm64.tar.gz\n" + linux + "  bin/package/sbxr-linux-arm64.tar.gz\n" + docker + arm + "\n" + brew,
	}
	for suite, extra := range map[string]string{
		"vm": "", "backup": "", "network": "", "docker": docker + amd + "\n",
		"credentials": "PASS: guest credential isolation\n",
		"daemon":      "PASS: systemd login and logout\n",
	} {
		records[prefix+suite+".txt"] = "Linux 5.15.0 x86_64\nglibc 2.35\n" + header + "bin/package/sbxr-linux-amd64.tar.gz: OK\n" + baseline + "  bin/package/sbxr-baseline-linux-amd64.tar.gz\n" + hosted + "  bin/package/sbxr-linux-amd64.tar.gz\n" + extra
	}

	root := fstest.MapFS{}
	for name, text := range records {
		root[name] = &fstest.MapFile{Data: []byte(text)}
	}

	want := mac + "  sbxr-darwin-arm64.tar.gz\n" + linux + "  sbxr-linux-arm64.tar.gz\n" + hosted + "  sbxr-linux-amd64.tar.gz\n"
	if got, err := verify(root, commit); err != nil || got != want {
		t.Fatalf("got %q, %v, want %q", got, err, want)
	}

	for _, tc := range []struct{ file, old, replacement string }{
		{image, `}`, `} `},
		{image, `"amd64"`, `"arm64"`},
		{build, header, header + header},
		{build, brew, ""},
		{build, arm, amd},
		{local, "2.35", "2.36"},
		{local, linux, linux + "0"},
		{local, docker, ""},
		{vm, baseline, mac},
		{vm, hosted, mac},
		{vm, "x86_64", "aarch64"},
		{vm, header, header + hosted + "  bin/package/sbxr-linux-amd64.tar.gz\n"},
		{prefix + "backup.txt", commit, commit + "0"},
		{prefix + "daemon.txt", "PASS:", "skip:"},
		{prefix + "credentials.txt", "isolation", "failure"},
		{prefix + "docker.txt", amd, arm},
	} {
		root[tc.file].Data = []byte(strings.Replace(records[tc.file], tc.old, tc.replacement, 1))
		if got, err := verify(root, commit); err == nil || got != "" {
			t.Errorf("%s: accepted replacement of %q with %q", tc.file, tc.old, tc.replacement)
		}

		root[tc.file].Data = []byte(records[tc.file])
	}
}
