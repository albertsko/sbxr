// Command sbxr-proof signs and verifies local rehearsal records, never releases.
package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

const (
	domain    = "sbxr-rehearsal-ed25519-v1"
	proofName = "proof.json"
	usage     = "usage: sbxr-proof keygen DIR | sign DIR PRIVATE_KEY | verify DIR PUBLIC_KEY"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 2 && args[0] == "keygen" {
		return keygen(args[1])
	}

	if len(args) != 3 || (args[0] != "sign" && args[0] != "verify") {
		return errors.New(usage)
	}

	root, err := openDir(args[1])
	if err != nil {
		return err
	}

	defer func() { _ = root.Close() }()

	data, err := manifest(root.FS())
	if err != nil {
		return err
	}

	if args[0] == "sign" {
		return sign(root, data, args[2])
	}

	return verify(root, data, args[2])
}

func openDir(path string) (*os.Root, error) {
	info, err := os.Lstat(filepath.Clean(path)) // #nosec G703 -- The caller chooses the local directory.
	if err != nil {
		return nil, fmt.Errorf("inspect directory: %w", err)
	}

	if !info.IsDir() {
		return nil, fmt.Errorf("%s: expected a directory, not a link or file", path)
	}

	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, fmt.Errorf("open directory: %w", err)
	}

	return root, nil
}

func keygen(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil { // #nosec G703 -- The caller chooses the identity directory.
		return fmt.Errorf("create identity directory: %w", err)
	}

	root, err := openDir(dir)
	if err != nil {
		return err
	}

	defer func() { _ = root.Close() }()

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return fmt.Errorf("generate identity: %w", err)
	}

	if err := create(root, "private.key", encodeKey("private", priv)); err != nil {
		return err
	}

	if err := create(root, "public.key", encodeKey("public", pub)); err != nil {
		_ = root.Remove("private.key")

		return err
	}

	return nil
}

func create(root *os.Root, name string, data []byte) error {
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create %s: %w", name, err)
	}

	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		_ = root.Remove(name)

		return fmt.Errorf("write %s: %w", name, err)
	}

	return nil
}

func encodeKey(kind string, key []byte) []byte {
	return fmt.Appendf(nil, "%s %s %x\n", domain, kind, key)
}

func readKey(path, kind string) ([]byte, error) {
	info, err := os.Lstat(path) // #nosec G703 -- The caller chooses the local key.
	if err != nil {
		return nil, fmt.Errorf("inspect key: %w", err)
	}

	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: expected a regular key file", path)
	}

	data, err := os.ReadFile(path) // #nosec G703 -- The caller chooses the local key.
	if err != nil {
		return nil, fmt.Errorf("read key: %w", err)
	}

	raw := bytes.TrimPrefix(data, []byte(domain+" "+kind+" "))

	key, err := hex.DecodeString(string(bytes.TrimSuffix(raw, []byte("\n"))))
	if err != nil || !bytes.Equal(data, encodeKey(kind, key)) {
		return nil, fmt.Errorf("%s: malformed rehearsal %s key", path, kind)
	}

	return key, nil
}

type entry struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

func manifest(root fs.FS) ([]byte, error) {
	var files []entry

	err := fs.WalkDir(root, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() && path != proofName {
			return nil
		}

		if !d.Type().IsRegular() {
			return fmt.Errorf("%s: expected a regular file", path)
		}

		if path == proofName {
			return nil
		}

		file, err := root.Open(path)
		if err != nil {
			return fmt.Errorf("open %s: %w", path, err)
		}

		defer func() { _ = file.Close() }()

		hash := sha256.New()
		if _, err := io.Copy(hash, file); err != nil {
			return fmt.Errorf("hash %s: %w", path, err)
		}

		files = append(files, entry{Path: path, SHA256: hex.EncodeToString(hash.Sum(nil))})

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("inventory rehearsal: %w", err)
	}

	data, err := json.Marshal(struct {
		Domain string  `json:"domain"`
		Files  []entry `json:"files"`
	}{Domain: domain, Files: files})
	if err != nil {
		return nil, fmt.Errorf("encode manifest: %w", err)
	}

	return data, nil
}

type proof struct {
	Manifest  jsontext.Value `json:"manifest"`
	Signature []byte         `json:"signature"`
}

func sign(root *os.Root, data []byte, path string) error {
	key, err := readKey(path, "private")
	if err != nil {
		return err
	}

	if len(key) != ed25519.PrivateKeySize || !bytes.Equal(key, ed25519.NewKeyFromSeed(key[:ed25519.SeedSize])) {
		return errors.New("invalid Ed25519 private key")
	}

	sig := ed25519.Sign(key, data)

	encoded, err := json.Marshal(proof{Manifest: data, Signature: sig})
	if err != nil {
		return fmt.Errorf("encode proof: %w", err)
	}

	tmp := ".proof-" + rand.Text()
	if err := create(root, tmp, encoded); err != nil {
		return err
	}

	if err := root.Rename(tmp, proofName); err != nil {
		_ = root.Remove(tmp)

		return fmt.Errorf("install proof: %w", err)
	}

	return nil
}

func verify(root *os.Root, data []byte, path string) error {
	pub, err := readKey(path, "public")
	if err != nil {
		return err
	}

	encoded, err := root.ReadFile(proofName)
	if err != nil {
		return fmt.Errorf("read proof: %w", err)
	}

	var p proof
	if err := json.Unmarshal(encoded, &p, json.RejectUnknownMembers(true)); err != nil {
		return fmt.Errorf("decode proof: %w", err)
	}

	if !bytes.Equal(p.Manifest, data) {
		return errors.New("rehearsal files do not match the manifest")
	}

	if len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, data, p.Signature) {
		return errors.New("invalid rehearsal signature")
	}

	return nil
}
