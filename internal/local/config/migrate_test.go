package config

import (
	"strings"
	"testing"
)

func TestMigrateNodeCurrentVersionIsUnchanged(t *testing.T) {
	t.Parallel()

	document, err := ParseGlobal("config.yaml", []byte("version: 1\n"))
	if err != nil {
		t.Fatal(err)
	}

	changed, err := MigrateNode(document.Node)
	if err != nil {
		t.Fatal(err)
	}

	if changed {
		t.Error("MigrateNode() changed a current-version document")
	}
}

func TestMigrateNodeRefusesFutureVersion(t *testing.T) {
	t.Parallel()

	document, err := ParseGlobal("config.yaml", []byte("version: 1\n"))
	if err != nil {
		t.Fatal(err)
	}

	version, err := mappingValue(document.Node, "version")
	if err != nil {
		t.Fatal(err)
	}

	version.Value = "2"

	_, err = MigrateNode(document.Node)
	if err == nil {
		t.Fatal("MigrateNode() succeeded, want future-version error")
	}

	if !strings.Contains(err.Error(), "upgrade sbxr") {
		t.Errorf("error = %q, want upgrade hint", err)
	}
}
