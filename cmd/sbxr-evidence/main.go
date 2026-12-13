// Command sbxr-evidence checks acceptance records and prints tested archive checksums.
package main

import (
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"runtime"
	"strings"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 3 && args[0] == "record" {
		return record(args[1], runtime.GOOS+"-"+runtime.GOARCH, args[2])
	}

	if len(args) != 2 || !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(args[1]) {
		return errors.New("usage: sbxr-evidence ROOT COMMIT (full lowercase commit SHA)")
	}

	root, err := os.OpenRoot(args[0])
	if err != nil {
		return fmt.Errorf("open evidence: %w", err)
	}

	defer func() { _ = root.Close() }()

	if err := checkBindings(root.FS(), args[1]); err != nil {
		return err
	}

	sums, err := verify(root.FS(), args[1])
	if err != nil {
		return err
	}

	if _, err := fmt.Print(sums); err != nil {
		return fmt.Errorf("write checksums: %w", err)
	}

	return nil
}

type images struct {
	index string
	child map[string]string
}

func readIndex(root fs.FS) (images, error) {
	data, err := fs.ReadFile(root, "index.json")
	if err != nil {
		return images{}, fmt.Errorf("read index: %w", err)
	}

	var index struct {
		Schema    int `json:"schemaVersion"`
		Manifests []struct {
			Digest   string `json:"digest"`
			Platform struct {
				OS   string `json:"os"`
				Arch string `json:"architecture"`
			} `json:"platform"`
		} `json:"manifests"`
	}
	if err := json.Unmarshal(data, &index); err != nil {
		return images{}, fmt.Errorf("decode index.json: %w", err)
	}

	child := make(map[string]string)

	digest := regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	for _, m := range index.Manifests {
		if m.Platform.OS != "linux" || !digest.MatchString(m.Digest) {
			return images{}, errors.New("invalid Linux manifest in index.json")
		}

		child[m.Platform.Arch] = m.Digest
	}

	if index.Schema != 2 || len(index.Manifests) != 2 || child["arm64"] == "" || child["amd64"] == "" || child["arm64"] == child["amd64"] {
		return images{}, errors.New("expected distinct arm64 and amd64 manifests in index.json")
	}

	return images{fmt.Sprintf("sha256:%x", sha256.Sum256(data)), child}, nil
}

const full = "full"

type target struct {
	name, host, arch string
	suites           []string
}

func targets() []target {
	return []target{
		{"darwin-arm64", "Darwin arm64", "arm64", []string{full}},
		{"linux-arm64", "Linux aarch64", "arm64", []string{full}},
		{"linux-amd64", "Linux x86_64", "amd64", []string{"vm", "network", "docker", "daemon", "credentials", "backup"}},
	}
}

func verify(root fs.FS, commit string) (string, error) {
	img, err := readIndex(root)
	if err != nil {
		return "", err
	}

	var sums strings.Builder

	for _, t := range targets() {
		var first archives

		for i, suite := range t.suites {
			file := "acceptance-" + t.name + "-" + suite + ".txt"
			if t.name == "darwin-arm64" {
				file = "acceptance-build.txt"
			}

			data, err := fs.ReadFile(root, file)
			if err != nil {
				return "", fmt.Errorf("read evidence: %w", err)
			}

			got, err := t.check(string(data), suite, commit, img)
			if err != nil {
				return "", fmt.Errorf("%s: %w", file, err)
			}

			if i > 0 && got != first {
				return "", fmt.Errorf("%s: archive checksums differ from first suite", file)
			}

			first = got
		}

		fmt.Fprintf(&sums, "%s  sbxr-%s.tar.gz\n", first.candidate, t.name)
	}

	return sums.String(), nil
}

type archives struct{ baseline, candidate string }

func (t target) check(record, suite, commit string, img images) (archives, error) {
	want := map[string]bool{t.host: true, "Commit: " + commit: true}

	dir := ""
	if strings.HasPrefix(t.name, "linux-") {
		dir = "bin/package/"
		want["glibc 2.35"] = true
	}

	if suite == full || suite == "docker" {
		want["Docker index: "+img.index] = true
		want["Docker image: "+img.child[t.arch]] = true
	}

	switch suite {
	case full:
		want["PASS: private Homebrew upgrade"] = true
	case "daemon":
		want["PASS: systemd login and logout"] = true
	case "credentials":
		want["PASS: guest credential isolation"] = true
	}

	var sums archives

	files := map[string]*string{
		dir + "sbxr-baseline-" + t.name + ".tar.gz": &sums.baseline,
		dir + "sbxr-" + t.name + ".tar.gz":          &sums.candidate,
	}
	if err := checkLines(record, want, files); err != nil {
		return archives{}, err
	}

	return sums, nil
}

func checkLines(record string, want map[string]bool, files map[string]*string) error {
	uname := regexp.MustCompile(`^Linux [^ ]+ (aarch64|x86_64)$`)
	field := regexp.MustCompile(`^\s*(Darwin|Linux|glibc|Commit|Docker (image|index)|PASS:)`)
	hash := regexp.MustCompile(`^[0-9a-f]{64}$`)

	for line := range strings.SplitSeq(record, "\n") {
		if field.MatchString(line) {
			line = uname.ReplaceAllString(line, "Linux $1")
			if !want[line] {
				return fmt.Errorf("unexpected or repeated line %q", line)
			}

			delete(want, line)

			continue
		}
		// sha256sum -c also prints "<path>: OK" during extraction.
		if !strings.Contains(line, ".tar.gz") || strings.HasSuffix(line, ": OK") {
			continue
		}

		sum, name, _ := strings.Cut(line, "  ")
		if files[name] == nil || !hash.MatchString(sum) {
			return fmt.Errorf("invalid or repeated checksum %q", line)
		}

		*files[name] = sum
		delete(files, name)
	}

	for line := range want {
		return fmt.Errorf("missing %q", line)
	}

	for name := range files {
		return fmt.Errorf("missing checksum for %s", name)
	}

	return nil
}
