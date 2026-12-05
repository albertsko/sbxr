package kernel_test

import (
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/build/kernel"
)

const (
	testAMD64 = "amd64"
	testARM64 = "arm64"
)

func TestCheckConfig(t *testing.T) {
	t.Parallel()

	fragments := os.DirFS("../../../scripts/guest-kernel/config")

	for _, arch := range []string{testAMD64, testARM64} {
		t.Run(arch, func(t *testing.T) {
			t.Parallel()

			common := readFile(t, fragments, "common.config")
			config := string(common) + string(readFile(t, fragments, arch+".config"))

			tests := []struct { //nolint:prealloc // Keep the fixed cases together before adding per-symbol cases.
				name string
				text string
				want []string
			}{
				{"valid", config, nil},
				{"invisible disabled", strings.ReplaceAll(config, "# CONFIG_DEBUG_INFO_BTF is not set\n", ""), nil},
				{"base small omitted", strings.ReplaceAll(config, "# CONFIG_BASE_SMALL is not set\n", ""), nil},
				{"duplicate", config + "CONFIG_MODULES=y\n", []string{"duplicate CONFIG_MODULES"}},
				{"invalid", config + "garbage\n", []string{"invalid config line"}},
				{"invalid UTF8", config + "# invalid \xff\n", []string{"UTF-8"}},
				{"CR lines", strings.ReplaceAll(config, "\n", "\r"), nil},
				{"CRLF lines", strings.ReplaceAll(config, "\n", "\r\n"), nil},
				{"CR duplicate", config + "# comment\rCONFIG_MODULES=y", []string{"duplicate CONFIG_MODULES"}},
				{"CR forbidden", config + "# comment\rCONFIG_TSI=y", []string{"fork-only"}},
				{"Unicode line boundary", config + "# comment\u2028CONFIG_TSI=y", []string{"fork-only"}},
				{
					"unix diag", strings.ReplaceAll(config, "CONFIG_UNIX_DIAG=y", "# CONFIG_UNIX_DIAG is not set"),
					[]string{"CONFIG_UNIX_DIAG: expected y"},
				},
			}
			for _, name := range []string{"AUTOFS_FS", "BINFMT_MISC"} {
				tests = append(tests, struct {
					name string
					text string
					want []string
				}{
					name,
					strings.ReplaceAll(config, "CONFIG_"+name+"=y\n", ""),
					[]string{"CONFIG_" + name + ": expected y"},
				})
			}

			diagnostics := strings.ReplaceAll(config, "# CONFIG_BASE_SMALL is not set", "CONFIG_BASE_SMALL=y")
			want := make([]string, 0, 6)
			want = append(want, "CONFIG_BASE_SMALL:", "CONFIG_LOG_BUF_SHIFT:")

			for _, name := range []string{"KALLSYMS", "SLUB_DEBUG", "DEBUG_BUGVERBOSE", "DEBUG_MEMORY_INIT"} {
				diagnostics = strings.ReplaceAll(diagnostics, "CONFIG_"+name+"=y\n", "")
				want = append(want, "CONFIG_"+name+":")
			}

			tests = append(tests, struct {
				name string
				text string
				want []string
			}{
				"diagnostics",
				strings.ReplaceAll(diagnostics, "CONFIG_LOG_BUF_SHIFT=16", "CONFIG_LOG_BUF_SHIFT=14"),
				want,
			})
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					t.Parallel()
					checkError(t, kernel.CheckConfig(arch, []byte(tt.text), fragments), tt.want)
				})
			}
		})
	}

	config := string(readFile(t, fragments, "common.config")) + string(readFile(t, fragments, "amd64.config"))
	checkError(t, kernel.CheckConfig(testARM64, []byte(config), fragments), []string{"CONFIG_ARM64_4K_PAGES:"})
	config = strings.NewReplacer(
		"CONFIG_AUDITSYSCALL=y\n", "",
		"CONFIG_PHYSICAL_START=0x1000000", "CONFIG_PHYSICAL_START=0x200000",
		`"landlock,yama,apparmor"`, `"apparmor"`,
		"# CONFIG_MODULES is not set", "CONFIG_MODULES=y",
	).Replace(config) + "CONFIG_EXTRA_DRIVER=m\n# CONFIG_TSI is not set\n"
	checkError(t, kernel.CheckConfig(testAMD64, []byte(config), fragments),
		[]string{
			"CONFIG_AUDITSYSCALL:", "CONFIG_PHYSICAL_START:", "CONFIG_LSM:",
			"CONFIG_MODULES:", "CONFIG_EXTRA_DRIVER:", "CONFIG_TSI:",
		})
}

func readFile(t *testing.T, filesystem fs.FS, name string) []byte {
	t.Helper()

	data, err := fs.ReadFile(filesystem, name)
	if err != nil {
		t.Fatal(err)
	}

	return data
}

func checkError(t *testing.T, err error, want []string) {
	t.Helper()

	if len(want) == 0 {
		if err != nil {
			t.Fatal(err)
		}

		return
	}

	if err == nil {
		t.Fatalf("expected error containing %v", want)
	}

	for _, text := range want {
		if !strings.Contains(err.Error(), text) {
			t.Errorf("error %q lacks %q", err, text)
		}
	}
}
