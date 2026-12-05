package agent

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	emptyCgroup = "populated 0\n"
	jobScope    = "system.slice/job.scope"
)

func writeCgroupFile(t *testing.T, root, path, content string) {
	t.Helper()

	full := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func cgroupFixture(t *testing.T, events map[string]string) string {
	t.Helper()

	root := t.TempDir()
	writeCgroupFile(t, root, "cgroup.controllers", "memory cpu\n")

	for path, data := range events {
		writeCgroupFile(t, root, filepath.Join(path, "cgroup.events"), data)

		if strings.HasSuffix(path, ".slice") {
			writeCgroupFile(t, root, filepath.Join(path, "cgroup.procs"), "")
		}
	}

	return root
}

func TestPopulatedUnits(t *testing.T) {
	t.Parallel()

	const live = "populated 1\nfrozen 0\n"

	root := cgroupFixture(t, map[string]string{
		systemSlice:                                         live,
		"system.slice/example.slice":                        live,
		"system.slice/example.slice/work.service":           live,
		"system.slice/example.slice/work.service/job.scope": live,
		"system.slice/example.slice/empty.service":          emptyCgroup,
		"system.slice/__job.service":                        live,
		"user.slice":                                        live,
		"user.slice/user-1000.slice":                        live,
		"user.slice/user-1000.slice/session-2.scope":        live,
		"sbxrshell.slice":                                   live,
		"sbxrshell.slice/sbxrshell-123.scope":               live,
		"unrelated.slice/unrelated.service":                 live,
	})

	got, err := populatedUnits(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]bool{
		"work.service":        true,
		"session-2.scope":     true,
		"sbxrshell-123.scope": true,
		"_job.service":        true,
	}
	if !maps.Equal(got, want) {
		t.Errorf("populated units = %v, want %v", got, want)
	}
}

func TestPopulatedUnitsUnavailable(t *testing.T) {
	t.Parallel()

	const live = "populated 1\n"
	for name, events := range map[string]map[string]string{
		"missing system slice":     {},
		"orphan populated slice":   {systemSlice: live},
		"inconsistent empty slice": {systemSlice: emptyCgroup, jobScope: live},
		"no owning unit":           {systemSlice: live, "system.slice/jobs": live},
		"missing population":       {systemSlice: "not_populated 1\n"},
		"bad population":           {systemSlice: "populated 10\n"},
		"repeated population":      {systemSlice: "populated 0\npopulated 1\n"},
		"oversize events":          {systemSlice: live + strings.Repeat("x", 4096)},
		"duplicate owner": {
			systemSlice: live, jobScope: live, "user.slice": live, "user.slice/job.scope": live,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if got, err := populatedUnits(t.Context(), cgroupFixture(t, events)); err == nil || got != nil {
				t.Errorf("populatedUnits = %v, %v, want unknown", got, err)
			}
		})
	}
}

func TestPopulatedUnitsMissingOptionalSlices(t *testing.T) {
	t.Parallel()

	root := cgroupFixture(t, map[string]string{systemSlice: emptyCgroup})
	if got, err := populatedUnits(t.Context(), root); err != nil || len(got) != 0 {
		t.Errorf("populatedUnits = %v, %v, want empty inventory", got, err)
	}
}

func TestPopulatedUnitsUnownedProcess(t *testing.T) {
	t.Parallel()

	const live = "populated 1\n"

	root := cgroupFixture(t, map[string]string{systemSlice: live, jobScope: live})
	writeCgroupFile(t, root, "system.slice/cgroup.procs", "123\n")

	if got, err := populatedUnits(t.Context(), root); err == nil || got != nil {
		t.Errorf("unowned process alongside a populated unit: got %v, %v, want unknown", got, err)
	}
}

func TestUnitCgroupEntryBudget(t *testing.T) {
	t.Parallel()

	root := cgroupFixture(t, map[string]string{systemSlice: emptyCgroup})

	inventory := cgroupInventory{remaining: 1}
	if _, err := inventory.visit(t.Context(), filepath.Join(root, systemSlice)); err == nil {
		t.Fatal("truncated directory inventory accepted")
	}
}
