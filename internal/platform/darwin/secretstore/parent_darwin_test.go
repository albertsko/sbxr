package secretstore

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

const staffGroupID = 20

func TestTrustedParentDirectory(t *testing.T) {
	t.Parallel()

	const (
		owner = 501
		other = 502
	)

	cases := []struct {
		name  string
		mode  os.FileMode
		uid   uint32
		gid   uint32
		trust bool
	}{
		{"owner private", 0o755, owner, staffGroupID, true},
		{"root private", 0o755, 0, 0, true},
		{"Homebrew Cellar admin group", 0o775, owner, adminGroupID, true},
		{"root admin group writable", 0o775, 0, adminGroupID, true},
		{"wheel group writable", 0o775, 0, 0, false},
		{"other group writable", 0o775, owner, staffGroupID, false},
		{"world writable", 0o757, owner, adminGroupID, false},
		{"world and group writable", 0o777, owner, adminGroupID, false},
		{"sticky world writable", os.ModeSticky | 0o777, 0, 0, false},
		{"other owner", 0o755, other, adminGroupID, false},
	}

	for _, test := range cases {
		if got := trustedParentDirectory(test.mode, test.uid, test.gid, owner); got != test.trust {
			t.Errorf("%s: trustedParentDirectory(%v, %d, %d) = %v, want %v",
				test.name, test.mode, test.uid, test.gid, got, test.trust)
		}
	}
}

func TestHasExtendedACL(t *testing.T) {
	t.Parallel()

	directory := resolvedTempDir(t)
	clearACL(t, directory)

	hasACL, err := hasExtendedACL(directory)
	if err != nil || hasACL {
		t.Fatalf("new directory: hasExtendedACL = %v, %v; want false, nil", hasACL, err)
	}

	target := filepath.Join(directory, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}

	clearACL(t, target)

	link := filepath.Join(directory, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	setACL(t, target)

	if hasACL, err := hasExtendedACL(target); err != nil || !hasACL {
		t.Fatalf("directory with ACL: hasExtendedACL = %v, %v; want true, nil", hasACL, err)
	}

	if hasACL, err := hasExtendedACL(link); err != nil || hasACL {
		t.Fatalf("symlink to directory with ACL: hasExtendedACL = %v, %v; want false, nil", hasACL, err)
	}
}

func TestValidateHelperGroupWritableParent(t *testing.T) {
	t.Parallel()

	cellar := filepath.Join(resolvedTempDir(t), "Cellar")
	helper := filepath.Join(cellar, "sbxr", "0.1.2", "libexec", "sbxr", helperName)

	if err := os.MkdirAll(filepath.Dir(helper), 0o755); err != nil {
		t.Fatal(err)
	}

	// A new directory can inherit an ACL from TMPDIR. Start from directories without ACLs.
	for directory := filepath.Dir(helper); directory != filepath.Dir(cellar); directory = filepath.Dir(directory) {
		clearACL(t, directory)
	}

	if err := os.WriteFile(helper, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	artifact, err := testHelperArtifact(helper)
	if err != nil {
		t.Fatal(err)
	}

	if err := validateHelper(helper, artifact); err != nil {
		t.Fatalf("private parents: %v", err)
	}

	if err := os.Chmod(cellar, 0o775); err != nil {
		t.Fatal(err)
	}

	// A group-writable parent with an ordinary group must fail.
	if untrusted, ok := untrustedGroup(t); ok {
		if err := os.Chown(cellar, -1, untrusted); err != nil {
			t.Fatal(err)
		}

		if code := failureCode(validateHelper(helper, artifact)); code != failureHelperIntegrity {
			t.Fatalf("parent writable by group %d: code = %q, want %s", untrusted, code, failureHelperIntegrity)
		}
	} else {
		t.Log("this process has no group other than wheel and admin, so the untrusted-group case is not tested on disk")
	}

	// The standard Homebrew layout: Cellar mode 0775 with group admin. Only admin members can set this group.
	err = os.Chown(cellar, -1, adminGroupID)

	switch {
	case err == nil:
		if err := validateHelper(helper, artifact); err != nil {
			t.Fatalf("parent writable by group admin: %v", err)
		}

		setACL(t, cellar)

		if code := failureCode(validateHelper(helper, artifact)); code != failureHelperIntegrity {
			t.Fatalf("admin-writable parent with ACL: code = %q, want %s", code, failureHelperIntegrity)
		}

		clearACL(t, cellar)
	case errors.Is(err, fs.ErrPermission):
		t.Logf("not an admin member, so the admin-group case is not tested on disk: %v", err)
	default:
		t.Fatal(err)
	}

	if err := os.Chmod(cellar, 0o757); err != nil {
		t.Fatal(err)
	}

	if code := failureCode(validateHelper(helper, artifact)); code != failureHelperIntegrity {
		t.Fatalf("world-writable parent: code = %q, want %s", code, failureHelperIntegrity)
	}
}

// untrustedGroup returns a group of this process that the helper check must not trust.
func untrustedGroup(t *testing.T) (int, bool) {
	t.Helper()

	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}

	for _, group := range append([]int{os.Getgid()}, groups...) {
		if group != 0 && group != adminGroupID {
			return group, true
		}
	}

	return 0, false
}

// resolvedTempDir returns a temporary directory without symlinks in its path.
// installedHelper resolves symlinks first, and on macOS the temporary directory is under /var.
func resolvedTempDir(t *testing.T) string {
	t.Helper()

	directory, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	return directory
}

func setACL(t *testing.T, path string) {
	t.Helper()

	output, err := exec.CommandContext(t.Context(), "/bin/chmod", "+a", "everyone allow add_file", path).
		CombinedOutput()
	if err != nil {
		t.Fatalf("chmod +a %s: %v: %s", path, err, output)
	}
}

func clearACL(t *testing.T, path string) {
	t.Helper()

	output, err := exec.CommandContext(t.Context(), "/bin/chmod", "-N", path).CombinedOutput()
	if err != nil {
		t.Fatalf("chmod -N %s: %v: %s", path, err, output)
	}
}
