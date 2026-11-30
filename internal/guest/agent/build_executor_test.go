package agent

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const executorTestID = "1234567890abcdefghijklmno"

func TestMergeBuildExecutors(t *testing.T) {
	t.Parallel()

	var a guestapi.GuestActivity

	a.Counts.Builds = 2
	a.Complete = true
	mergeBuildExecutors(&a, 1, nil)

	if a.Counts.Builds != 2 || !a.Complete {
		t.Fatalf("overlap inflated or erased recorded solves: %+v", a)
	}

	a.Complete, a.Reason = false, "build_history_unavailable"
	mergeBuildExecutors(&a, 3, nil)

	if a.Counts.Builds != 3 || a.Complete || a.Reason != "build_history_unavailable" {
		t.Fatalf("executor evidence cleared a history failure: %+v", a)
	}

	a.Complete, a.Reason = true, ""
	mergeBuildExecutors(&a, 0, io.ErrUnexpectedEOF)

	if a.Counts.Builds != 3 || a.Complete || a.Reason != "build_executor_inventory_unavailable" {
		t.Fatalf("executor failure lost positive evidence or appeared healthy: %+v", a)
	}
}

func TestBuildExecutorClassification(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		parent, name, want string
	}{
		{systemSlice, "system.slice:docker:" + executorTestID, executorTestID},
		{systemSlice, "docker-" + executorTestID + ".scope", executorTestID},
		{executorParent, executorTestID, executorTestID},
		{systemSlice, "docker-" + strings.Repeat("a", 64) + ".scope", ""},
		{systemSlice, "other-system.slice:docker:" + executorTestID, ""},
		{systemSlice, "docker-" + executorTestID + ".scope.extra", ""},
		{systemSlice, "system.slice:docker:" + strings.ToUpper(executorTestID), ""},
		{systemSlice, executorTestID, ""},
	} {
		if got := executorGroupID(tc.parent, tc.name); got != tc.want {
			t.Fatalf("group %s/%s: got %q, want %q", tc.parent, tc.name, got, tc.want)
		}
	}
}

func TestBuildExecutorInventory(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, events string
		bundle       bool
		live         uint32
		fail         bool
	}{
		{"healthy zero", "populated 0\n", false, 0, false},
		{"live detached executor", "populated 1\n", false, 1, false},
		{"live bundle", "populated 1\n", true, 1, false},
		{"unmatched bundle", "populated 0\n", true, 0, true},
		{"unreadable population", "frozen 0\n", false, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			groups := t.TempDir()
			bundles := t.TempDir()
			writeCgroupFile(t, groups, "system.slice/docker.service/cgroup.events", "populated 1\n")
			writeCgroupFile(t, groups, "system.slice/system.slice:docker:"+executorTestID+"/cgroup.events", tc.events)

			if tc.bundle {
				if err := os.Mkdir(filepath.Join(bundles, executorTestID), 0o700); err != nil {
					t.Fatal(err)
				}
			}

			live, err := buildExecutors(t.Context(), groups, bundles)
			if live != tc.live || (err != nil) != tc.fail {
				t.Fatalf("live = %d, %v", live, err)
			}

			// A second unavailable source must not erase evidence already read from the kernel.
			live, err = buildExecutors(t.Context(), groups, filepath.Join(bundles, "missing"))
			if live != tc.live || err == nil {
				t.Fatalf("missing bundle inventory: live = %d, %v", live, err)
			}
		})
	}
}

func TestBuildExecutorScanLimit(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeCgroupFile(t, dir, "entry", "")

	remaining := 1
	if _, err := executorEntries(dir, &remaining); err != nil || remaining != 0 {
		t.Fatalf("first directory: remaining = %d, %v", remaining, err)
	}

	if _, err := executorEntries(dir, &remaining); err == nil {
		t.Fatal("scan ignored the shared directory entry limit")
	}
}
