package dockerproxy

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrivateBindSources(t *testing.T) {
	t.Parallel()

	for _, body := range []string{
		`{"HostConfig":{"Binds":["/run/sbxr/dockerd.sock:/engine"]}}`,
		`{"HostConfig":{"Mounts":[{"Type":"bind","Source":"/var/run/sbxr","Target":"/state"}]}}`,
		`{"HostConfig":{"Binds":["/:/guest:ro"]}}`,
	} {
		if err := rejectPrivateBindSources([]byte(body)); err == nil {
			t.Errorf("accepted private mount: %s", body)
		}
	}

	for _, body := range []string{
		`{"HostConfig":{"Binds":["public:/state"]}}`,
		`{"HostConfig":{"Mounts":[{"Type":"bind","Source":"/run/sbxr-example","Target":"/work"}]}}`,
	} {
		if err := rejectPrivateBindSources([]byte(body)); err != nil {
			t.Errorf("ordinary mount rejected: %v", err)
		}
	}
}

func TestResolveBindWithMissingChild(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	target, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}

	link := filepath.Join(dir, "alias")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	got, err := resolveBindSource(filepath.Join(link, "missing", "child"))
	if err != nil || got != filepath.Join(target, "missing", "child") {
		t.Fatalf("resolve bind: got %q, %v", got, err)
	}
}
