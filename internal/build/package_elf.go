package build

import (
	"debug/elf"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

// VerifyLinux checks both host objects, not the guest kernel or initramfs.
func VerifyLinux(root, arch string) error {
	for _, path := range []string{cliPath, runtimePath + "libkrun.so"} {
		if err := verifyELF(filepath.Join(root, path), arch); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}

	return nil
}

func verifyELF(path, arch string) error {
	f, err := elf.Open(path)
	if err != nil {
		return fmt.Errorf("open ELF: %w", err)
	}
	defer func() { _ = f.Close() }()

	machine := map[string]elf.Machine{"amd64": elf.EM_X86_64, "arm64": elf.EM_AARCH64}
	if f.Machine != machine[arch] || f.Class != elf.ELFCLASS64 || f.Data != elf.ELFDATA2LSB {
		return fmt.Errorf("expected Linux %s ELF, got %s %s %s", arch, f.Machine, f.Class, f.Data)
	}

	for _, tag := range []elf.DynTag{elf.DT_RPATH, elf.DT_RUNPATH} {
		paths, err := f.DynString(tag)
		if err != nil {
			return fmt.Errorf("read %s: %w", tag, err)
		}

		if len(paths) != 0 {
			return fmt.Errorf("unexpected %s: %v", tag, paths)
		}
	}

	libs, err := f.ImportedLibraries()
	if err != nil {
		return fmt.Errorf("read dependencies: %w", err)
	}

	needs, err := f.DynamicVersionNeeds()
	if err != nil {
		return fmt.Errorf("read symbol versions: %w", err)
	}

	return checkDependencies(libs, needs)
}

func checkDependencies(libs []string, needs []elf.DynamicVersionNeed) error {
	for _, lib := range libs {
		switch lib {
		case "libc.so.6", "libm.so.6", "libdl.so.2", "libpthread.so.0", "librt.so.1",
			"libgcc_s.so.1", "ld-linux-x86-64.so.2", "ld-linux-aarch64.so.1":
		default:
			return fmt.Errorf("unexpected native dependency: %s", lib)
		}
	}

	found := false

	for _, lib := range needs {
		for _, dep := range lib.Needs {
			if !strings.HasPrefix(dep.Dep, "GLIBC_") {
				continue
			}

			if !supportedGLIBC(dep.Dep) {
				return fmt.Errorf("%s requires %s, expected glibc 2.35 or earlier", lib.Name, dep.Dep)
			}

			found = true
		}
	}

	if !found {
		return errors.New("missing glibc symbol versions")
	}

	return nil
}

func supportedGLIBC(name string) bool {
	version, ok := strings.CutPrefix(name, "GLIBC_2.")
	if !ok {
		return false
	}

	minor, patch, hasPatch := strings.Cut(version, ".")

	n, err := strconv.ParseUint(minor, 10, 32)
	if err != nil || n > 35 {
		return false
	}

	if !hasPatch {
		return true
	}

	p, err := strconv.ParseUint(patch, 10, 32)

	return err == nil && (n < 35 || p == 0)
}
