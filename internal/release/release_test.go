package release

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func digest(s string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(s)))
}

func fixture(t *testing.T, target string) map[string]string {
	t.Helper()

	license, err := os.ReadFile("LICENSE.md")
	if err != nil {
		t.Fatal(err)
	}

	kernel, lib := (candidate{Target: target}).components()
	files := map[string]string{
		"bin/sbxr": "cli", runtimePath + "initramfs.cpio": "init", kernel: kernel, lib: target,
		licensePath: string(license), licenses + "libkrun.LICENSE": "apache",
		licenses + "linux/COPYING": "linux", licenses + "linux/LICENSES/preferred/GPL-2.0": "gpl",
		licenses + "linux/LICENSES/exceptions/Linux-syscall-note": "note",
	}

	sources, err := goLicenseFiles(target)
	if err != nil {
		t.Fatal(err)
	}

	for name, source := range sources {
		data, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}

		files[name] = string(data)
	}

	m := manifest{"1.0.0-rc.1", target, "6.18.67-sbxr.1-local", "1.19.8-sbxr.1-local", map[string]string{}}
	for _, name := range []string{"bin/sbxr", runtimePath + "initramfs.cpio", kernel, lib} {
		m.SHA256[name] = digest(files[name])
	}

	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}

	files[manifestPath] = string(data) + "\n"

	return files
}

func pack(t *testing.T, files map[string]string, duplicate bool) string {
	t.Helper()

	var buf bytes.Buffer

	gz := gzip.NewWriter(&buf)
	w := tar.NewWriter(gz)

	for name, content := range files {
		h := tar.Header{Name: "sbxr/" + name, Size: int64(len(content)), Mode: 0o644}

		if duplicate {
			duplicate = false

			if err := w.WriteHeader(&h); err != nil {
				t.Fatal(err)
			}

			if _, err := w.Write([]byte(content)); err != nil {
				t.Fatal(err)
			}
		}

		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}

		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	return buf.String()
}

func write(t *testing.T, file, content string) {
	t.Helper()

	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func inputs(t *testing.T, dir string) map[string]string {
	t.Helper()

	env := map[string]string{
		"SBXR_TAG": "v1.0.0-rc.1", "SBXR_VERSION": "1.0.0-rc.1",
		"SBXR_COMMIT": strings.Repeat("a", 40), "SBXR_IMAGE_DIGEST": "sha256:" + digest("image"),
		"KERNEL_CANDIDATE_VERSION": "6.18.67-sbxr.1-local", "LIBKRUN_CANDIDATE_VERSION": "1.19.8-sbxr.1-local",
		"LOCAL_KERNEL_SHA256": digest(runtimePath + "Image"), "LOCAL_KERNEL_LINUX_AMD64_SHA256": digest(runtimePath + "vmlinux"),
		"LOCAL_LIBKRUN_SHA256": digest("darwin-arm64"), "LOCAL_LIBKRUN_LINUX_ARM64_SHA256": digest("linux-arm64"),
		"LOCAL_LIBKRUN_LINUX_AMD64_SHA256": digest("linux-amd64"),
	}

	for _, target := range []string{"darwin-arm64", "linux-arm64", "linux-amd64"} {
		name := "sbxr-" + target + ".tar.gz"
		data := pack(t, fixture(t, target), false)
		write(t, filepath.Join(dir, name), data)
		write(t, filepath.Join(dir, name+".sha256"), digest(data)+"  "+name+"\n")
		env["ACCEPTED_"+strings.ToUpper(strings.ReplaceAll(target, "-", "_"))+"_SHA256"] = digest(data)
	}

	return env
}

func TestStageAndVerify(t *testing.T) {
	t.Chdir("../..")
	input := t.TempDir()
	output := filepath.Join(t.TempDir(), "release")
	env := inputs(t, input)
	get := func(key string) string { return env[key] }
	stage := []string{"stage", input, output}
	verify := []string{"verify", output}

	if err := Run(stage, get); err != nil {
		t.Fatal(err)
	}

	if err := Run(verify, get); err != nil {
		t.Fatal(err)
	}

	for k, value := range env {
		env[k] = ""
		if err := Run(verify, get); err == nil {
			t.Errorf("accepted missing %s", k)
		}

		env[k] = value
	}

	for _, name := range []string{"manifest.json", "SHA256SUMS", "sbxr-linux-arm64.tar.gz.sha256", "sbxr-linux-amd64.tar.gz"} {
		file := filepath.Join(output, name)

		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}

		write(t, file, "changed")

		if err := Run(verify, get); err == nil {
			t.Errorf("accepted altered %s", name)
		}

		write(t, file, string(data))
	}

	write(t, filepath.Join(output, "extra"), "extra")

	if err := Run(verify, get); err == nil {
		t.Fatal("accepted extra asset")
	}
}

func TestStageRejectsUnacceptedInputs(t *testing.T) {
	t.Chdir("../..")
	input := t.TempDir()
	output := filepath.Join(t.TempDir(), "release")
	env := inputs(t, input)

	get := func(key string) string { return env[key] }
	for key, bad := range map[string]string{
		"LOCAL_KERNEL_SHA256": digest("wrong"), "LOCAL_LIBKRUN_LINUX_AMD64_SHA256": digest("wrong"),
		"ACCEPTED_DARWIN_ARM64_SHA256": digest("wrong"), "SBXR_COMMIT": strings.Repeat("g", 40),
		"SBXR_IMAGE_DIGEST": "sha256:abc",
	} {
		old := env[key]

		env[key] = bad
		if err := Run([]string{"stage", input, output}, get); err == nil {
			t.Fatalf("accepted wrong %s", key)
		}

		if _, err := os.Stat(output); !os.IsNotExist(err) {
			t.Fatal("invalid stage exposed output")
		}

		env[key] = old
	}

	for _, v := range []string{"1", "1.2", "1.2.3-01", "1.2.03", "v1.0.0"} {
		env["SBXR_VERSION"], env["SBXR_TAG"] = v, "v"+v
		if _, err := load(get); err == nil {
			t.Errorf("accepted version %q", v)
		}
	}
}

func TestArchive(t *testing.T) {
	t.Chdir("../..")
	env := inputs(t, t.TempDir())

	r, err := load(func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}

	c := r.Candidates[0]
	original := fixture(t, c.Target)

	for name, mutate := range map[string]func(map[string]string){
		"unexpected license": func(f map[string]string) { f[licenses+"go/example.org/mod@v1.0.0/LICENSE"] = "unrelated" },
		"missing guest license": func(f map[string]string) {
			for name := range f {
				if strings.HasPrefix(name, licenses+"go/github.com/creack/pty@") {
					delete(f, name)
				}
			}
		},
		"changed Go license": func(f map[string]string) { f[licenses+"go/LICENSE"] = "other" },
		"missing":            func(f map[string]string) { delete(f, licensePath) },
		"changed license":    func(f map[string]string) { f[licensePath] = "other" },
		"unsafe":             func(f map[string]string) { f[licenses+"go/../bad/LICENSE"] = "x" },
		"extra":              func(f map[string]string) { f["bin/other"] = "extra" },
		"empty":              func(f map[string]string) { f[licenses+"linux/COPYING"] = "" },
		"runtime":            func(f map[string]string) { f["bin/sbxr"] = "different" },
		"target": func(f map[string]string) {
			f[manifestPath] = strings.ReplaceAll(f[manifestPath], c.Target, "linux-arm64")
		},
		"version":   func(f map[string]string) { f[manifestPath] = strings.ReplaceAll(f[manifestPath], r.Version, "2.0.0") },
		"duplicate": func(map[string]string) {},
	} {
		files := maps.Clone(original)
		mutate(files)

		if err := r.archive(strings.NewReader(pack(t, files, name == "duplicate")), c); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}
