package homebrew

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocal(t *testing.T) {
	t.Parallel()

	var out strings.Builder

	hash := strings.Repeat("a", 64)
	if err := Render(&out, []string{"local", "1.0.0-rc.2", "/my tap/#1.tar.gz", hash}); err != nil {
		t.Fatal(err)
	}

	got := out.String()
	if !strings.Contains(got, `url "file:///my%20tap/%231.tar.gz"`) ||
		!strings.Contains(got, `sha256 "`+hash+`"`) || strings.Count(got, `url "`) != 1 {
		t.Fatal(got)
	}
}

func TestRelease(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	current := filepath.Join(dir, "sbxr.rb")
	write(t, current, `  version "1.9.9"`)

	for _, platform := range []string{"darwin-arm64", "linux-amd64", "linux-arm64"} {
		name := "sbxr-" + platform + ".tar.gz"
		path := filepath.Join(dir, name)
		write(t, path, platform)
		write(t, path+".sha256", fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(platform)), name))
	}

	var out strings.Builder

	args := []string{"release", "1.10.0", dir, current}
	if err := Render(&out, args); err != nil {
		t.Fatal(err)
	}

	got := out.String()
	if !strings.Contains(got, `version "1.10.0"`) || strings.Contains(got, "file://") || strings.Count(got, `url "`) != 3 {
		t.Fatal(got)
	}

	for block, platform := range map[string]string{"on_macos": "darwin-arm64", "on_intel": "linux-amd64", "on_arm": "linux-arm64"} {
		want := fmt.Sprintf(`%s do url "https://github.com/albertsko/sbxr/releases/download/v1.10.0/sbxr-%s.tar.gz" sha256 "%x"`,
			block, platform, sha256.Sum256([]byte(platform)))
		if !strings.Contains(strings.Join(strings.Fields(got), " "), want) {
			t.Fatalf("missing %s in %s", want, got)
		}
	}

	out.Reset()

	if err := Render(&out, []string{"rehearse", "1.10.0-rc.1", dir}); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out.String(), "/v1.10.0-rc.1/") {
		t.Fatal(out.String())
	}

	write(t, filepath.Join(dir, "sbxr-linux-arm64.tar.gz"), "changed")
	out.Reset()

	if err := Render(&out, args); err == nil || out.Len() != 0 {
		t.Fatalf("accepted modified archive: %v, %s", err, out.String())
	}
}

func TestStableUpgrade(t *testing.T) {
	t.Parallel()

	if err := checkUpgrade("v1.0.0", "-"); err != nil {
		t.Fatal(err)
	}

	if err := checkUpgrade("v1.0.0-rc.1", "-"); err == nil {
		t.Fatal("accepted prerelease for first publication")
	}

	path := filepath.Join(t.TempDir(), "sbxr.rb")
	for _, previous := range []string{"", `version "1.9.0"`, `version "1.10.0"`, `version "bad"`, "version \"1.0.0\"\nversion \"1.1.0\""} {
		write(t, path, previous)

		if err := checkUpgrade("v1.9.0", path); err == nil {
			t.Fatalf("accepted %q", previous)
		}
	}
}

func write(t *testing.T, path, text string) {
	t.Helper()

	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}
