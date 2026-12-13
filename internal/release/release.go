// Package release stages accepted host archives without rebuilding them.
package release

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/mod/semver"
)

type candidate struct {
	Target        string `json:"target"`
	Archive       string `json:"archive"`
	SHA256        string `json:"sha256"`
	KernelSHA256  string `json:"kernel_sha256"`
	LibkrunSHA256 string `json:"libkrun_sha256"`
}

type release struct {
	Version     string      `json:"version"`
	Tag         string      `json:"tag"`
	Commit      string      `json:"commit"`
	ImageDigest string      `json:"image_digest"`
	Kernel      string      `json:"kernel"`
	Libkrun     string      `json:"libkrun"`
	Candidates  []candidate `json:"candidates"`
}

func load(env func(string) string) (release, error) {
	r := release{
		Version: env("SBXR_VERSION"), Tag: env("SBXR_TAG"),
		Commit: env("SBXR_COMMIT"), ImageDigest: env("SBXR_IMAGE_DIGEST"),
		Kernel: env("KERNEL_CANDIDATE_VERSION"), Libkrun: env("LIBKRUN_CANDIDATE_VERSION"),
		Candidates: []candidate{
			{"darwin-arm64", "sbxr-darwin-arm64.tar.gz", env("ACCEPTED_DARWIN_ARM64_SHA256"), env("LOCAL_KERNEL_SHA256"), env("LOCAL_LIBKRUN_SHA256")},
			{"linux-arm64", "sbxr-linux-arm64.tar.gz", env("ACCEPTED_LINUX_ARM64_SHA256"), env("LOCAL_KERNEL_SHA256"), env("LOCAL_LIBKRUN_LINUX_ARM64_SHA256")},
			{"linux-amd64", "sbxr-linux-amd64.tar.gz", env("ACCEPTED_LINUX_AMD64_SHA256"), env("LOCAL_KERNEL_LINUX_AMD64_SHA256"), env("LOCAL_LIBKRUN_LINUX_AMD64_SHA256")},
		},
	}
	for _, version := range []string{r.Version, r.Kernel, r.Libkrun} {
		v := "v" + version
		if !semver.IsValid(v) || semver.Canonical(v)+semver.Build(v) != v {
			return release{}, fmt.Errorf("expected full semantic version, got %q", version)
		}
	}

	if r.Tag != "v"+r.Version {
		return release{}, errors.New("SBXR_TAG must match v<SBXR_VERSION>")
	}

	if !regexp.MustCompile(`^[0-9a-fA-F]{40}$`).MatchString(r.Commit) {
		return release{}, errors.New("expected a 40-digit hexadecimal SBXR_COMMIT")
	}

	if !regexp.MustCompile(`^sha256:[0-9a-f]{64}$`).MatchString(r.ImageDigest) {
		return release{}, errors.New("expected sha256:<64 lowercase hex digits> in SBXR_IMAGE_DIGEST")
	}

	hash := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for _, c := range r.Candidates {
		if !hash.MatchString(c.SHA256) || !hash.MatchString(c.KernelSHA256) || !hash.MatchString(c.LibkrunSHA256) {
			return release{}, fmt.Errorf("%s: missing or invalid acceptance or component SHA256", c.Target)
		}
	}

	return r, nil
}

// Run compares both staged and previously prepared releases to independent inputs.
func Run(args []string, env func(string) string) error {
	stage := len(args) == 3 && args[0] == "stage"
	if !stage && (len(args) != 2 || args[0] != "verify") {
		return errors.New("usage: sbxr-release stage INPUT_DIR OUTPUT_DIR | verify OUTPUT_DIR")
	}

	r, err := load(env)
	if err != nil {
		return err
	}

	output := args[len(args)-1]
	if stage {
		return r.stage(args[1], output)
	}

	return r.verify(output)
}

func (r release) metadata() (map[string]string, error) {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode release manifest: %w", err)
	}

	files := map[string]string{"manifest.json": string(data) + "\n"}

	var sums strings.Builder

	for _, c := range r.Candidates {
		line := c.SHA256 + "  " + c.Archive + "\n"
		files[c.Archive+".sha256"] = line
		sums.WriteString(line)
	}

	files["SHA256SUMS"] = sums.String()

	return files, nil
}

func regular(name string, limit int64) error {
	info, err := os.Lstat(name)
	if err != nil {
		return fmt.Errorf("inspect asset: %w", err)
	}

	if !info.Mode().IsRegular() || info.Size() > limit {
		return fmt.Errorf("not a regular file within size limit: %s", name)
	}

	return nil
}

func copyAsset(src, dst string) error {
	if err := regular(src, 1<<30); err != nil {
		return err
	}

	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open input: %w", err)
	}

	defer func() { _ = in.Close() }()

	out, err := os.Create(dst)
	if err != nil {
		return fmt.Errorf("create asset: %w", err)
	}

	_, err = io.Copy(out, in)

	return errors.Join(err, out.Close())
}

func (r release) stage(input, output string) error {
	output = filepath.Clean(output)

	tmp, err := os.MkdirTemp(filepath.Dir(output), ".sbxr-release-*")
	if err != nil {
		return fmt.Errorf("create staging directory: %w", err)
	}

	defer func() { _ = os.RemoveAll(tmp) }()

	for _, c := range r.Candidates {
		for _, name := range []string{c.Archive, c.Archive + ".sha256"} {
			src := filepath.Join(input, name)
			if err := copyAsset(src, filepath.Join(tmp, name)); err != nil {
				return fmt.Errorf("stage %s: %w", name, err)
			}
		}
	}

	files, err := r.metadata()
	if err != nil {
		return err
	}

	for _, name := range []string{"SHA256SUMS", "manifest.json"} {
		if err := os.WriteFile(filepath.Join(tmp, name), []byte(files[name]), 0o600); err != nil {
			return fmt.Errorf("stage release metadata: %w", err)
		}
	}

	if err := r.verify(tmp); err != nil {
		return err
	}

	if err := os.Rename(tmp, output); err != nil {
		return fmt.Errorf("install release in new directory %s: %w", output, err)
	}

	return nil
}

func (r release) verify(dir string) error {
	files, err := r.metadata()
	if err != nil {
		return err
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("list assets: %w", err)
	}

	if len(entries) != len(files)+len(r.Candidates) {
		return fmt.Errorf("unexpected asset count in %s", dir)
	}

	// Check spelling even on case-insensitive filesystems.
	present := make(map[string]bool, len(entries))
	for _, entry := range entries {
		present[entry.Name()] = true
	}

	for name, want := range files {
		if !present[name] {
			return fmt.Errorf("missing asset %s", name)
		}

		file := filepath.Join(dir, name)
		if err := regular(file, int64(len(want))); err != nil {
			return err
		}

		data, err := os.ReadFile(file)
		if err != nil {
			return fmt.Errorf("read metadata: %w", err)
		}

		if string(data) != want {
			return fmt.Errorf("unexpected contents of %s", name)
		}
	}

	for _, c := range r.Candidates {
		if !present[c.Archive] {
			return fmt.Errorf("missing asset %s", c.Archive)
		}

		if err := r.check(filepath.Join(dir, c.Archive), c); err != nil {
			return fmt.Errorf("%s: %w", c.Archive, err)
		}
	}

	return nil
}

func (r release) check(name string, c candidate) error {
	if err := regular(name, 1<<30); err != nil {
		return err
	}

	f, err := os.Open(name)
	if err != nil {
		return fmt.Errorf("open candidate: %w", err)
	}

	defer func() { _ = f.Close() }()

	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return fmt.Errorf("hash candidate: %w", err)
	}

	if fmt.Sprintf("%x", sum.Sum(nil)) != c.SHA256 {
		return errors.New("archive differs from accepted SHA256")
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewind candidate: %w", err)
	}

	return r.archive(f, c)
}
