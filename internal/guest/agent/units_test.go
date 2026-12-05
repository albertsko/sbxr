package agent

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWorkUnitTypes(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"job.service", "init-worker.scope", "work.socket", "work.timer", "work.path"} {
		if !isWorkUnit(name) {
			t.Errorf("%s must be observed", name)
		}
	}

	for _, name := range []string{
		"init.scope", "etc.mount", "docker0.device", "work.swap", "work.target", "work.slice", "work.automount",
	} {
		if isWorkUnit(name) {
			t.Errorf("%s is not independent user work", name)
		}
	}
}

func TestEffectiveUnitIdentity(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	fragment := filepath.Join(dir, "example.service")

	dropIn := filepath.Join(dir, "override.conf")
	for _, path := range []string{fragment, dropIn} {
		if err := os.WriteFile(path, []byte("[Unit]\nDescription=first\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	properties := "Id=example.service\nTransient=no\nActiveState=active\nNeedDaemonReload=no\nSourcePath=" +
		"\nFragmentPath=" + fragment + "\nDropInPaths=" + dropIn

	first, err := parseUnit(properties)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(dropIn, []byte("[Unit]\nDescription=other\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	changed, err := parseUnit(properties)
	if err != nil {
		t.Fatal(err)
	}

	if changed.identity == first.identity || !changed.active {
		t.Fatal("an in-place edit did not change the effective active unit identity")
	}

	if err := os.Remove(dropIn); err != nil {
		t.Fatal(err)
	}

	if _, err := parseUnit(properties); err == nil {
		t.Fatal("a missing effective drop-in must invalidate the inventory")
	}
}
