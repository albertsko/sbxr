package vmm

import (
	"slices"
	"strings"
	"testing"
)

func TestRequiredSymbolFields(t *testing.T) {
	t.Parallel()

	common := []string{
		"krun_create_ctx",
		"krun_free_ctx",
		"krun_set_vm_config",
		"krun_set_kernel",
		"krun_add_disk",
		"krun_add_net_unixgram",
		"krun_disable_implicit_vsock",
		"krun_add_vsock",
		"krun_add_vsock_port2",
		"krun_set_console_output",
		"krun_set_balloon_free_page_reporting_mode",
		"krun_start_enter",
	}

	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			t.Parallel()

			got := symbolNames(requiredSymbolFields(goos))

			want := slices.Clone(common)
			if goos == "darwin" {
				want = append(want, "krun_get_shutdown_eventfd")
			}

			slices.Sort(got)
			slices.Sort(want)

			if !slices.Equal(got, want) {
				t.Errorf("required symbols for %s = %q, want %q", goos, got, want)
			}
		})
	}
}

func TestMissingSymbolsErrorIncludesEveryNameAndVersion(t *testing.T) {
	t.Parallel()

	err := missingSymbolsError([]string{"krun_two", "krun_one"})
	for _, want := range []string{expectedLibkrunVersion, "krun_one", "krun_two"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missingSymbolsError() = %q, want it to contain %q", err, want)
		}
	}
}

func TestFreePageReportingMode(t *testing.T) {
	t.Parallel()

	if got := freePageReportingMode("darwin"); got != freePageReportingReplace {
		t.Errorf("freePageReportingMode(darwin) = %d, want %d", got, freePageReportingReplace)
	}

	if got := freePageReportingMode("linux"); got != freePageReportingDefault {
		t.Errorf("freePageReportingMode(linux) = %d, want %d", got, freePageReportingDefault)
	}
}

func symbolNames(fields []symbolField) []string {
	names := make([]string, len(fields))
	for i, field := range fields {
		names[i] = field.name
	}

	return names
}
