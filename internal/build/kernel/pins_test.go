//nolint:goconst // Literal versions and URLs keep the independent expectations readable.
package kernel_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
)

func TestKernelSourceURLMatchesVersion(t *testing.T) {
	t.Parallel()

	config, err := os.ReadFile("../../../mise.toml")
	if err != nil {
		t.Fatal(err)
	}

	declaration := regexp.MustCompile(`(?m)^KERNEL_SOURCE_URL = (?s:""".*?"""|[^\n]+)$`).Find(config)
	if declaration == nil {
		t.Fatal("missing KERNEL_SOURCE_URL declaration")
	}

	for _, test := range []struct {
		version string
		want    string
	}{
		{"6.18.65", "https://cdn.kernel.org/pub/linux/kernel/v6.x/linux-6.18.65.tar.xz"},
		{"7.1.2", "https://cdn.kernel.org/pub/linux/kernel/v7.x/linux-7.1.2.tar.xz"},
	} {
		t.Run(test.version, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()

			fixture := fmt.Appendf(nil, "[env]\nKERNEL_VERSION = %q\n%s\n", test.version, declaration)
			if err := os.WriteFile(filepath.Join(dir, "mise.toml"), fixture, 0o600); err != nil {
				t.Fatal(err)
			}

			command := exec.CommandContext(t.Context(), "mise", "-C", dir, "env", "--json")
			command.Env = append(os.Environ(), "MISE_TRUSTED_CONFIG_PATHS="+dir)

			output, err := command.Output()
			if err != nil {
				t.Fatalf("mise env: %v", err)
			}

			var env map[string]string
			if err := json.Unmarshal(output, &env); err != nil {
				t.Fatal(err)
			}

			if got := env["KERNEL_SOURCE_URL"]; got != test.want {
				t.Errorf("KERNEL_SOURCE_URL = %q, want %q", got, test.want)
			}
		})
	}
}
