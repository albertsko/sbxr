package main

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
)

func TestNativeBindings(t *testing.T) {
	t.Parallel()

	const runFile = "run.json"

	commit := strings.Repeat("a", 40)
	run := fmt.Sprintf(`{"id":42,"run_attempt":1,"head_sha":%q,"event":"pull_request",
		"repository":{"full_name":%q},"head_repository":{"full_name":%q},
		"path":%q,"conclusion":"success"}`, commit, repository, repository, workflow)
	root := fstest.MapFS{
		runFile:                    {Data: []byte(run)},
		"acceptance-build.txt":     {Data: []byte("macOS")},
		"acceptance-upgrade.jsonl": {Data: []byte("upgrade")},
	}

	var merged strings.Builder

	for _, platform := range targets() {
		for _, suite := range platform.suites {
			b := binding{Run: 42, Attempt: 1, Commit: commit, Target: platform.name, Suite: suite, Hashes: nil}
			name := b.name()
			root[name+".txt"] = &fstest.MapFile{Data: []byte(platform.name)}
			root[name+".jsonl"] = &fstest.MapFile{Data: []byte(name)}

			if platform.arch == "amd64" {
				merged.WriteString(name)
			}

			data, err := b.encode(root)
			if err != nil {
				t.Fatal(err)
			}

			root[name+".json"] = &fstest.MapFile{Data: data}
		}
	}

	if err := checkBindings(root, commit); err != nil {
		t.Fatal(err)
	}

	for _, change := range []struct{ file, value string }{
		{"acceptance-linux-arm64-full.jsonl", merged.String()},
		{"acceptance-linux-amd64-vm.txt", "other build"},
		{"acceptance-linux-amd64-network.json", "other binding"},
		{"acceptance-upgrade.jsonl", "other upgrade"},
		{runFile, strings.Replace(run, `"id":42`, `"id":43`, 1)},
		{runFile, strings.Replace(run, `"run_attempt":1`, `"run_attempt":2`, 1)},
		{runFile, strings.Replace(run, workflow, "other.yml", 1)},
		{runFile, strings.ReplaceAll(run, repository, "fork/sbxr")},
		{runFile, strings.Replace(run, commit, strings.Repeat("b", 40), 1)},
	} {
		old := root[change.file].Data
		root[change.file].Data = []byte(change.value)

		if err := checkBindings(root, commit); err == nil {
			t.Errorf("accepted changed %s: %s", change.file, change.value)
		}

		root[change.file].Data = old
	}

	delete(root, "acceptance-linux-arm64-full.json")

	if err := checkBindings(root, commit); err == nil {
		t.Fatal("accepted missing binding")
	}
}
