package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strconv"
)

const (
	repository = "albertsko/sbxr"
	workflow   = ".github/workflows/linux-kvm.yml"
	macTarget  = "darwin-arm64"
)

// Each native runner binds the raw test stream to its build record before transfer.
// The final rehearsal signature covers these bindings, not a production approval.
type binding struct {
	Run     int64             `json:"run"`
	Attempt int64             `json:"attempt"`
	Commit  string            `json:"commit"`
	Target  string            `json:"target"`
	Suite   string            `json:"suite"`
	Hashes  map[string]string `json:"sha256"`
}

func (b binding) name() string {
	return "acceptance-" + b.Target + "-" + b.Suite
}

func (b binding) encode(root fs.FS) ([]byte, error) {
	if b.Run <= 0 || b.Attempt <= 0 || !regexp.MustCompile(`^[a-f0-9]{40}$`).MatchString(b.Commit) {
		return nil, errors.New("missing or invalid acceptance identity")
	}

	files := []string{b.name() + ".txt", b.name() + ".jsonl"}
	if b.Target == macTarget {
		files[0] = "acceptance-build.txt"
		files = append(files, "acceptance-upgrade.jsonl")
	}

	b.Hashes = make(map[string]string)

	for _, name := range files {
		data, err := fs.ReadFile(root, name)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}

		b.Hashes[name] = fmt.Sprintf("%x", sha256.Sum256(data))
	}

	data, err := json.Marshal(b, json.Deterministic(true))
	if err != nil {
		return nil, fmt.Errorf("encode binding: %w", err)
	}

	return data, nil
}

func record(dir, platform, suite string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open results: %w", err)
	}

	defer func() { _ = root.Close() }()

	runID, err := strconv.ParseInt(os.Getenv("SBXR_RUN_ID"), 10, 64)
	if err != nil {
		return fmt.Errorf("run ID: %w", err)
	}

	attempt, err := strconv.ParseInt(os.Getenv("SBXR_RUN_ATTEMPT"), 10, 64)
	if err != nil {
		return fmt.Errorf("run attempt: %w", err)
	}

	b := binding{Run: runID, Attempt: attempt, Commit: os.Getenv("SBXR_COMMIT"), Target: platform, Suite: suite, Hashes: nil}

	data, err := b.encode(root.FS())
	if err != nil {
		return err
	}

	if err := root.WriteFile(b.name()+".json", data, 0o600); err != nil {
		return fmt.Errorf("write binding: %w", err)
	}

	return nil
}

func checkBindings(root fs.FS, commit string) error {
	type repo struct {
		Name string `json:"full_name"`
	}

	var info struct {
		ID         int64  `json:"id"`
		Attempt    int64  `json:"run_attempt"`
		Head       string `json:"head_sha"`
		Repository repo   `json:"repository"`
		Source     repo   `json:"head_repository"`
		Path       string `json:"path"`
		Conclusion string `json:"conclusion"`
		Event      string `json:"event"`
	}

	data, err := fs.ReadFile(root, "run.json")
	if err != nil {
		return fmt.Errorf("read workflow: %w", err)
	}

	if err := json.Unmarshal(data, &info); err != nil {
		return fmt.Errorf("decode workflow: %w", err)
	}

	if info.Head != commit || info.Repository.Name != repository || info.Source.Name != repository ||
		info.Path != workflow || info.Conclusion != "success" ||
		(info.Event != "pull_request" && info.Event != "push" && info.Event != "workflow_dispatch" && info.Event != "schedule") {
		return errors.New("unexpected rehearsal workflow origin or result")
	}

	for _, t := range targets() {
		for _, suite := range t.suites {
			b := binding{Run: info.ID, Attempt: info.Attempt, Commit: commit, Target: t.name, Suite: suite, Hashes: nil}

			expected, err := b.encode(root)
			if err != nil {
				return err
			}

			got, err := fs.ReadFile(root, b.name()+".json")
			if err != nil || !bytes.Equal(got, expected) {
				return fmt.Errorf("missing or mismatched binding for %s", b.name())
			}
		}
	}

	return nil
}
