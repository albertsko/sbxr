import subprocess
import sys
import tempfile
import unittest
from pathlib import Path


HERE = Path(__file__).resolve().parent


class AssertConfigTest(unittest.TestCase):
    def config(self, arch):
        return "".join((HERE / "config" / f"{name}.config").read_text()
                       for name in ("common", arch))

    def run_check(self, arch, text):
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / ".config"
            path.write_text(text)
            return subprocess.run(
                [sys.executable, HERE / "assert-config.py", arch, path],
                capture_output=True, text=True, check=False,
            )

    def test_valid_arches_and_invisible_disabled_symbol(self):
        for arch in ("amd64", "arm64"):
            with self.subTest(arch=arch):
                config = self.config(arch).replace("# CONFIG_DEBUG_INFO_BTF is not set\n", "")
                result = self.run_check(arch, config)
                self.assertEqual(result.returncode, 0, result.stderr)

    def test_reports_all_resolution_failures(self):
        config = self.config("amd64")
        config = config.replace("CONFIG_AUDITSYSCALL=y\n", "")
        config = config.replace("CONFIG_PHYSICAL_START=0x1000000", "CONFIG_PHYSICAL_START=0x200000")
        config = config.replace('"landlock,yama,apparmor"', '"apparmor"')
        config = config.replace("# CONFIG_MODULES is not set", "CONFIG_MODULES=y")
        config += "CONFIG_EXTRA_DRIVER=m\n# CONFIG_TSI is not set\n"
        result = self.run_check("amd64", config)
        self.assertNotEqual(result.returncode, 0)
        for name in ("AUDITSYSCALL", "PHYSICAL_START", "LSM", "MODULES", "EXTRA_DRIVER", "TSI"):
            self.assertIn(f"CONFIG_{name}:", result.stderr)

    def test_systemd_binfmt_automount_requires_both_filesystems(self):
        for arch in ("amd64", "arm64"):
            for name in ("AUTOFS_FS", "BINFMT_MISC"):
                with self.subTest(arch=arch, name=name):
                    config = self.config(arch).replace(f"CONFIG_{name}=y\n", "")
                    result = self.run_check(arch, config)
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn(f"CONFIG_{name}: expected y", result.stderr)

    def test_wrong_arch(self):
        result = self.run_check("arm64", self.config("amd64"))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("CONFIG_ARM64_4K_PAGES:", result.stderr)

    def test_pid_limit_and_kernel_diagnostics(self):
        for arch in ("amd64", "arm64"):
            config = self.config(arch).replace("# CONFIG_BASE_SMALL is not set\n", "")
            result = self.run_check(arch, config)
            self.assertEqual(result.returncode, 0, result.stderr)
            config += "CONFIG_BASE_SMALL=y\n"
            for name in ("KALLSYMS", "SLUB_DEBUG", "DEBUG_BUGVERBOSE", "DEBUG_MEMORY_INIT"):
                config = config.replace(f"CONFIG_{name}=y\n", "")
            result = self.run_check(arch, config.replace("CONFIG_LOG_BUF_SHIFT=16", "CONFIG_LOG_BUF_SHIFT=14"))
            self.assertNotEqual(result.returncode, 0)
            for name in ("BASE_SMALL", "KALLSYMS", "SLUB_DEBUG", "DEBUG_BUGVERBOSE", "DEBUG_MEMORY_INIT", "LOG_BUF_SHIFT"):
                self.assertIn(f"CONFIG_{name}:", result.stderr)

    def test_engine_inventory_requires_unix_diag(self):
        for arch in ("arm64", "amd64"):
            config = self.config(arch).replace("CONFIG_UNIX_DIAG=y", "# CONFIG_UNIX_DIAG is not set")
            result = self.run_check(arch, config)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("CONFIG_UNIX_DIAG: expected y", result.stderr)

    def test_ambiguous_config_rejected(self):
        result = self.run_check("arm64", self.config("arm64") + "CONFIG_MODULES=y\n")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("duplicate CONFIG_MODULES", result.stderr)


if __name__ == "__main__":
    unittest.main()
