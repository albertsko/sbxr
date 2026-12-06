//nolint:paralleltest // Fixtures change cwd.
package release

import (
	"os/exec"
	"path/filepath"
	"testing"
)

func TestHostOnlyArchives(t *testing.T) { //nolint:paralleltest // Fixtures change cwd.
	for _, added := range []string{"", "kernel", "root.ext4", "test-overlay.cpio"} {
		t.Run(added, func(t *testing.T) {
			f := newArchiveFixture(t)
			if added != "" {
				f.payloads["darwin-arm64/libexec/sbxr/"+added] = []byte("forbidden guest payload")
			}

			f.write(t)

			err := CheckArchives(f.dist, "1.2.3")
			if (err != nil) != (added != "") {
				t.Fatalf("added %q: %v", added, err)
			}

			if added != "" {
				return
			}

			for _, name := range archiveNames("1.2.3") {
				output, err := exec.CommandContext(t.Context(), "tar", "-tzf", filepath.Join(f.dist, name)).
					CombinedOutput()
				if err != nil {
					t.Fatalf("list %s: %v %s", name, err, output)
				}

				t.Logf("%s:\n%s", name, output)
			}
		})
	}
}
