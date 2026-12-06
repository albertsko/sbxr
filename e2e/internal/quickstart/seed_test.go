package quickstart

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSeedReleaseUsesPrivateProfile(t *testing.T) {
	t.Parallel()

	for _, scenario := range []string{"valid", "dirty-cache", "wrong-doctor", "failed-seed"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()

			prefix := t.TempDir()
			for _, dir := range []string{"bin", "k", "s", "h"} {
				if err := os.Mkdir(filepath.Join(prefix, dir), 0o700); err != nil {
					t.Fatal(err)
				}
			}

			digest := "sha256:" + strings.Repeat("a", 64)
			body := "#!/bin/sh\n[ \"$XDG_CACHE_HOME\" = \"$HOME/../k\" ] || exit 1\n"

			body += "[ \"$1\" = seed ] && [ \"$3\" = /layout ] && [ \"$5\" = " + digest + " ] || exit 1\n"
			if scenario == "failed-seed" {
				body += "exit 1\n"
			}

			tool := filepath.Join(prefix, "seed")
			if err := os.WriteFile(tool, []byte(body), 0o700); err != nil {
				t.Fatal(err)
			}

			doctor := "#!/bin/sh\necho 'built-in " + digest + "; cache verified'\n"
			if scenario == "wrong-doctor" {
				doctor = "#!/bin/sh\necho wrong\n"
			}

			if err := os.WriteFile(filepath.Join(prefix, "bin", "sbxr"), []byte(doctor), 0o700); err != nil {
				t.Fatal(err)
			}

			r := runner{env: Env{Prefix: prefix}, token: "fixture-secret", vars: map[string]string{
				"HOME": prefix + "/h", "XDG_CACHE_HOME": prefix + "/h/../k", "XDG_STATE_HOME": prefix + "/s",
			}}
			if scenario == "dirty-cache" {
				if err := os.WriteFile(filepath.Join(prefix, "k", "unrelated"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}

			err := r.seedRelease(t.Context(), tool, "/layout", digest)
			if (err != nil) != (scenario != "valid") {
				t.Fatalf("seed error: %v", err)
			}
		})
	}
}
