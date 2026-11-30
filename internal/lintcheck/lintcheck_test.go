// Package lintcheck proves that the depguard, forbidigo, and sloglint rules
// in .golangci.yml fail on the fixture module in fixture/.
//
// Each fixture line that must fail ends with a comment such as
// "// want: depguard:proto forbidigo:recover". The test runs golangci-lint
// on the fixture module and expects exactly these diagnostics, so a rule
// that stops matching and a rule that matches too much both fail.
package lintcheck

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	fixtureDir = "fixture"
	configPath = "../../.golangci.yml"
	wantMarker = "// want: "
	// exitIssues is the golangci-lint exit status when it reports issues.
	exitIssues = 1
)

var (
	depguardList  = regexp.MustCompile(`from list '([^']+)'`)
	forbidigoRule = regexp.MustCompile(`because "(os\.Exit|recover) `)
)

type report struct {
	Issues []struct {
		FromLinter string
		Text       string
		Pos        struct {
			Filename string
			Line     int
		}
	}
}

func TestFixtureDiagnostics(t *testing.T) {
	t.Parallel()

	want := wantedDiagnostics(t)
	got := lintFixture(t)

	for _, d := range missing(want, got) {
		t.Errorf("missing diagnostic: %s", d)
	}

	for _, d := range missing(got, want) {
		t.Errorf("unexpected diagnostic: %s", d)
	}
}

// wantedDiagnostics reads the want comments of the fixture module. It skips
// the stub modules, which golangci-lint does not lint.
func wantedDiagnostics(t *testing.T) []string {
	t.Helper()

	var want []string

	err := filepath.WalkDir(fixtureDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() && path == filepath.Join(fixtureDir, "stub") {
			return filepath.SkipDir
		}

		if d.IsDir() || filepath.Ext(path) != ".go" {
			return nil
		}

		rel, err := filepath.Rel(fixtureDir, path)
		if err != nil {
			return err //nolint:wrapcheck // The test reports the error with context.
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return err //nolint:wrapcheck // The test reports the error with context.
		}

		scanner := bufio.NewScanner(bytes.NewReader(data))
		for line := 1; scanner.Scan(); line++ {
			_, keys, ok := strings.Cut(scanner.Text(), wantMarker)
			if !ok {
				continue
			}

			for key := range strings.FieldsSeq(keys) {
				want = append(want, diagnostic(filepath.ToSlash(rel), line, key))
			}
		}

		return nil
	})
	if err != nil {
		t.Fatalf("read fixture wants: %v", err)
	}

	if len(want) == 0 {
		t.Fatal("found no want comments in the fixture module")
	}

	return want
}

func lintFixture(t *testing.T) []string {
	t.Helper()

	config, err := filepath.Abs(configPath)
	if err != nil {
		t.Fatalf("resolve config path: %v", err)
	}

	cmd := exec.CommandContext(t.Context(), "golangci-lint", "run",
		"--config", config,
		"--enable-only", "depguard,forbidigo,sloglint",
		"--output.json.path", "stdout",
		"--output.text.path", "stderr",
		"--show-stats=false",
		"./...",
	)
	cmd.Dir = fixtureDir

	cmd.Env = append(os.Environ(), "GOWORK=off")

	var stdout, stderr bytes.Buffer

	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err = cmd.Run()

	t.Logf("golangci-lint output:\n%s", stderr.String())

	var exitErr *exec.ExitError
	if err != nil && (!errors.As(err, &exitErr) || exitErr.ExitCode() != exitIssues) {
		t.Fatalf("run golangci-lint: %v", err)
	}

	var rep report

	err = json.Unmarshal(stdout.Bytes(), &rep)
	if err != nil {
		t.Fatalf("decode golangci-lint JSON: %v\n%s", err, stdout.String())
	}

	got := make([]string, 0, len(rep.Issues))
	for _, issue := range rep.Issues {
		got = append(got, diagnostic(issue.Pos.Filename, issue.Pos.Line, key(issue.FromLinter, issue.Text)))
	}

	return got
}

// key names the rule behind a diagnostic, in the form of the want comments.
func key(linter, text string) string {
	re := map[string]*regexp.Regexp{"depguard": depguardList, "forbidigo": forbidigoRule}[linter]
	if re == nil {
		return linter
	}

	m := re.FindStringSubmatch(text)
	if m == nil {
		return linter + ":?" + text
	}

	return linter + ":" + m[1]
}

func diagnostic(file string, line int, key string) string {
	return file + ":" + strconv.Itoa(line) + " " + key
}

// missing returns the entries of want that got lacks, counting duplicates.
func missing(want, got []string) []string {
	left := slices.Clone(got)

	var out []string

	for _, w := range want {
		i := slices.Index(left, w)
		if i < 0 {
			out = append(out, w)

			continue
		}

		left = slices.Delete(left, i, i+1)
	}

	return out
}
