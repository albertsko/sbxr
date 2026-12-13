// Package homebrew renders local and GitHub release formulae from the same template.
package homebrew

import (
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"text/template"

	"golang.org/x/mod/semver"
)

//go:embed sbxr.rb.in
var formula string

type source struct {
	URL, SHA256 string
}

const usage = `usage: sbxr-tap local VERSION ARCHIVE SHA256
       sbxr-tap rehearse VERSION DIRECTORY
       sbxr-tap release VERSION DIRECTORY CURRENT_FORMULA_OR_-`

// Render writes a native file formula or a checked three-platform release formula.
// Only use "-" for the first release, when the tap has no sbxr formula.
func Render(out io.Writer, args []string) error {
	if len(args) < 3 {
		return errors.New(usage)
	}

	mode, version, path := args[0], args[1], args[2]

	tag := "v" + version
	if semver.Canonical(tag) != tag {
		return fmt.Errorf("expected a full semantic version without build metadata, got %q", version)
	}

	sources := make(map[string]*source)

	switch {
	case mode == "local" && len(args) == 4:
		if !filepath.IsAbs(path) || !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(args[3]) {
			return errors.New("expected an absolute archive path and SHA-256 digest")
		}

		var file url.URL

		file.Scheme, file.Path = "file", path

		sources[runtime.GOOS+"-"+runtime.GOARCH] = &source{URL: file.String(), SHA256: args[3]}
	case mode == "release" && len(args) == 4:
		if err := checkUpgrade(tag, args[3]); err != nil {
			return err
		}

		fallthrough
	case mode == "rehearse" && len(args) == 3:
		for _, platform := range []string{"darwin-arm64", "linux-amd64", "linux-arm64"} {
			name := "sbxr-" + platform + ".tar.gz"

			digest, err := checkedDigest(filepath.Join(path, name))
			if err != nil {
				return err
			}

			sources[platform] = &source{
				URL:    "https://github.com/albertsko/sbxr/releases/download/" + tag + "/" + name,
				SHA256: digest,
			}
		}
	default:
		return errors.New(usage)
	}

	tmpl := template.Must(template.New("sbxr").Delims("<<", ">>").Parse(formula))
	if err := tmpl.Execute(out, struct {
		Version string
		Sources map[string]*source
	}{version, sources}); err != nil {
		return fmt.Errorf("render formula: %w", err)
	}

	return nil
}

func checkUpgrade(tag, current string) error {
	if semver.Prerelease(tag) != "" {
		return fmt.Errorf("cannot publish prerelease %s to the stable tap", tag)
	}

	if current == "-" {
		return nil
	}

	data, err := os.ReadFile(current)
	if err != nil {
		return fmt.Errorf("read current formula: %w", err)
	}

	versions := regexp.MustCompile(`(?m)^[ \t]*version[ \t]+"([^"]+)"[ \t]*$`).FindAllSubmatch(data, -1)
	if len(versions) != 1 {
		return fmt.Errorf("expected one explicit version in %s", current)
	}

	previous := "v" + string(versions[0][1])
	if semver.Canonical(previous) != previous || semver.Compare(tag, previous) <= 0 {
		return fmt.Errorf("expected %s to be newer than a valid tap version, got %q", tag, previous)
	}

	return nil
}

func checkedDigest(path string) (string, error) {
	record, err := os.ReadFile(path + ".sha256")
	if err != nil {
		return "", fmt.Errorf("read checksum: %w", err)
	}

	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open candidate: %w", err)
	}
	defer func() { _ = file.Close() }()

	hash := sha256.New()

	size, err := io.Copy(hash, file)
	if err != nil {
		return "", fmt.Errorf("hash %s: %w", path, err)
	}

	digest := fmt.Sprintf("%x", hash.Sum(nil))

	fields := strings.Fields(string(record))
	if size == 0 || len(fields) != 2 || fields[0] != digest || fields[1] != filepath.Base(path) {
		return "", fmt.Errorf("empty archive or checksum mismatch for %s", path)
	}

	return digest, nil
}
