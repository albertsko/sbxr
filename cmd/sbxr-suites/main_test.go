package main

import (
	"fmt"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestNativeCoverage(t *testing.T) {
	t.Parallel()

	full, err := selectTests("full", runtime.GOOS)
	if err != nil {
		t.Fatal(err)
	}

	for _, pkg := range []string{e2e, vm, proxy, backup} {
		t.Run(pkg, func(t *testing.T) {
			t.Parallel()

			cmd := exec.CommandContext(t.Context(), "go", "test", "-list", "^Test", pkg)

			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("list tests: %v\n%s", err, out)
			}

			var listed, assigned []string

			for line := range strings.Lines(string(out)) {
				if strings.HasPrefix(line, "Test") {
					listed = append(listed, strings.TrimSpace(line))
				}
			}

			for _, entry := range full {
				if entry.pkg == pkg {
					assigned = append(assigned, entry.name)
				}
			}

			slices.Sort(listed)
			slices.Sort(assigned)

			if !slices.Equal(listed, assigned) {
				t.Errorf("listed: %v\nassigned: %v", listed, assigned)
			}
		})
	}
}

func TestMatrix(t *testing.T) {
	t.Parallel()

	for _, platform := range []string{"linux", "darwin"} {
		t.Run(platform, func(t *testing.T) {
			t.Parallel()

			full, err := selectTests("full", platform)
			if err != nil {
				t.Fatal(err)
			}

			var merged strings.Builder

			for _, suite := range []string{"vm", "daemon", "docker", "credentials", "network", "backup"} {
				tests, err := selectTests(suite, platform)
				if err != nil || len(tests) == 0 {
					t.Fatalf("%s: tests=%v err=%v", suite, tests, err)
				}

				filter := regexp.MustCompile(pattern(tests))
				for _, entry := range full {
					if filter.MatchString(entry.name) != slices.Contains(tests, entry) ||
						filter.MatchString(entry.name+"More") || filter.MatchString("Other"+entry.name) {
						t.Errorf("%s: incorrect selection for %v", suite, entry)
					}

					if filter.MatchString(entry.name) {
						fmt.Fprintf(&merged, `{"Action":"pass","Package":%q,"Test":%q}`+"\n", entry.pkg, entry.name)
					}
				}

				fmt.Fprintf(&merged, `{"Action":"pass","Package":%q}`+"\n", e2e)
			}

			if err := verify(strings.NewReader(merged.String()), full); err != nil {
				t.Fatal(err)
			}

			smoke, err := selectTests("smoke", platform)
			if err != nil {
				t.Fatal(err)
			}

			want := []test{{e2e, "TestRunningVMLock"}, {e2e, "TestOfflineBoot"}, {vm, "TestLibkrunConfiguration"}}
			if platform == "linux" {
				want = append(want, test{e2e, "TestOwnerSIGTERM"})
			}

			if !slices.Equal(smoke, want) {
				t.Errorf("smoke: %v, want %v", smoke, want)
			}

			for _, entry := range smoke {
				if !slices.Contains(full, entry) {
					t.Errorf("smoke test missing from full: %v", entry)
				}
			}
		})
	}
}

func TestVerify(t *testing.T) {
	t.Parallel()

	const pass = `{"Action":"pass","Package":"example","Test":"TestA"}` + "\n"

	for name, input := range map[string]string{
		"missing":       "",
		"duplicate":     pass + pass,
		"wrong package": `{"Action":"pass","Package":"other","Test":"TestA"}`,
		"package only":  `{"Action":"pass","Package":"example"}`,
		"subtest only":  `{"Action":"pass","Package":"example","Test":"TestA/child"}`,
		"unexpected":    pass + `{"Action":"pass","Package":"example","Test":"TestB"}`,
		"subtest skip":  pass + `{"Action":"skip","Package":"example","Test":"TestA/child"}`,
		"package skip":  pass + `{"Action":"skip","Package":"example"}`,
		"failed":        pass + `{"Action":"fail","Package":"example"}`,
		"truncated":     pass + `{`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if err := verify(strings.NewReader(input), []test{{"example", "TestA"}}); err == nil {
				t.Fatal("accepted invalid evidence")
			}
		})
	}
}
