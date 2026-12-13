package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func succeed(t *testing.T, args ...string) {
	t.Helper()

	if err := run(args); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
}

func reject(t *testing.T, args ...string) {
	t.Helper()

	if err := run(args); err == nil {
		t.Fatalf("accepted %v", args)
	}
}

func identity(t *testing.T) (string, string) {
	t.Helper()

	dir := filepath.Join(t.TempDir(), "keys")
	succeed(t, "keygen", dir)

	return filepath.Join(dir, "private.key"), filepath.Join(dir, "public.key")
}

func write(t *testing.T, path, text string) {
	t.Helper()

	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) []byte {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return data
}

func TestRecursiveProof(t *testing.T) {
	t.Parallel()

	priv, pub := identity(t)
	dir := t.TempDir()

	record := filepath.Join(dir, "record")
	if err := os.Mkdir(record, 0o700); err != nil {
		t.Fatal(err)
	}

	meta := filepath.Join(record, ".metadata")
	write(t, meta, "tested")
	succeed(t, "sign", record, priv)
	succeed(t, "sign", dir, priv)
	succeed(t, "verify", dir, pub)
	succeed(t, "verify", record, pub)

	write(t, meta, "changed")
	reject(t, "verify", dir, pub)
	write(t, meta, "tested")

	extra := filepath.Join(record, "extra")
	write(t, extra, "extra")
	reject(t, "verify", dir, pub)

	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}

	succeed(t, "verify", dir, pub)

	nested := filepath.Join(record, proofName)
	if err := os.Remove(nested); err != nil {
		t.Fatal(err)
	}

	reject(t, "verify", dir, pub)
	reject(t, "verify", record, pub)
}

func TestTrust(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	priv, pub := identity(t)
	_, other := identity(t)
	succeed(t, "sign", dir, priv)
	reject(t, "verify", dir, other)
	reject(t, "verify", dir, priv)
	reject(t, "sign", dir, pub)

	write(t, other, "malformed")
	reject(t, "verify", dir, other)
	reject(t, "sign", dir, other)

	path := filepath.Join(dir, proofName)
	raw := read(t, path)
	write(t, path, string(bytes.Replace(raw, []byte(domain), []byte("release"), 1)))
	reject(t, "verify", dir, pub)

	raw[len(raw)-7] ^= 1
	write(t, path, string(raw))
	reject(t, "verify", dir, pub)
}

func TestNoOverwrite(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"private.key", "public.key"} {
		dir := t.TempDir()
		path := filepath.Join(dir, name)
		write(t, path, "original")
		reject(t, "keygen", dir)

		if string(read(t, path)) != "original" {
			t.Fatalf("replaced %s", name)
		}
	}
}

func TestSymlinks(t *testing.T) {
	t.Parallel()

	priv, pub := identity(t)

	for _, name := range []string{"file", proofName} {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "file"), "original")
		succeed(t, "sign", dir, priv)

		path := filepath.Join(dir, name)

		target := filepath.Join(t.TempDir(), name)
		if err := os.Rename(path, target); err != nil {
			t.Fatal(err)
		}

		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}

		reject(t, "sign", dir, priv)
		reject(t, "verify", dir, pub)
	}
}
