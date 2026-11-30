"""Check the exact GoReleaser outputs against their verified staging directories."""

import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tarfile


def require(condition, message):
    if not condition:
        raise SystemExit(message)


def digest(stream):
    return hashlib.file_digest(stream, "sha256").hexdigest()


def inspect_linux(lib, arch):
    dynamic = subprocess.check_output(["readelf", "-dW", lib], text=True)
    require(re.findall(r"\(SONAME\).*?\[(.*?)\]", dynamic) == ["libkrun.so.1"], dynamic)
    require(not re.search(r"\((?:RPATH|RUNPATH)\)", dynamic), dynamic)
    allowed = {"libgcc_s.so.1", "libc.so.6"}
    if arch == "amd64":
        allowed.add("ld-linux-x86-64.so.2")
    needed = set(re.findall(r"\(NEEDED\).*?\[(.*?)\]", dynamic))
    require("libc.so.6" in needed and needed <= allowed, dynamic)
    symbols = subprocess.check_output(["readelf", "-W", "--dyn-syms", lib], text=True)
    versions = re.findall(r"@GLIBC_(\d+(?:\.\d+)+)", symbols)
    parts = lambda v: tuple(map(int, v.split(".")))
    require(versions and max(map(parts, versions)) <= parts(os.environ["LIBKRUN_GLIBC_FLOOR"]), "glibc floor")


LINUX_LOADERS = {"amd64": "/lib64/ld-linux-x86-64.so.2", "arm64": "/lib/ld-linux-aarch64.so.1"}


def inspect_linux_main(binary, arch):
    # purego.Dlopen with CGO_ENABLED=0 links the main dynamically against the
    # system loader and libc. Allow exactly that closure and nothing else.
    program = subprocess.check_output(["readelf", "-lWd", binary], text=True)
    loaders = re.findall(r"\[Requesting program interpreter: (.*?)\]", program)
    require(loaders == [LINUX_LOADERS[arch]], f"Linux main loader: {loaders}")
    require(not re.search(r"\((?:RPATH|RUNPATH)\)", program), "Linux main has RPATH or RUNPATH")
    needed = set(re.findall(r"\(NEEDED\).*?\[(.*?)\]", program))
    require("libc.so.6" in needed and needed <= {"libc.so.6", "libdl.so.2", "libpthread.so.0"}, f"Linux main NEEDED: {sorted(needed)}")
    symbols = subprocess.check_output(["readelf", "-W", "--dyn-syms", binary], text=True)
    versions = re.findall(r"@GLIBC_(\d+(?:\.\d+)+)", symbols)
    parts = lambda v: tuple(map(int, v.split(".")))
    require(all(parts(v) <= parts(os.environ["LIBKRUN_GLIBC_FLOOR"]) for v in versions), "Linux main glibc floor")


def check(path, target, binary):
    system, arch = target.split("-")
    darwin = system == "darwin"
    if not darwin:
        inspect_linux_main(binary, arch)
    library = "libkrun.1.dylib" if darwin else "libkrun.so.1"
    names = ["kernel", "initramfs.cpio", "root.ext4", "manifest.json", "kernel-NOTICE.txt", library]
    if darwin:
        names.append("sbxr-keychain-helper")
    stage = Path("bin/release-payloads") / target
    remaining = {"bin/sbxr", *("libexec/sbxr/" + n for n in names)}
    directories = {"bin", "libexec", "libexec/sbxr"}
    with tarfile.open(path, "r|gz") as archive:
        for member in archive:
            name = member.name
            if member.isdir() and name in directories:
                directories.remove(name)
                require(not member.mode & 0o7022, f"unsafe directory: {name}")
                continue
            require(member.type in {tarfile.REGTYPE, tarfile.AREGTYPE} and name in remaining, f"unexpected member: {name}")
            remaining.remove(name)
            mode = 0o755 if name in {"bin/sbxr", "libexec/sbxr/sbxr-keychain-helper", "libexec/sbxr/" + library} else 0o644
            require(member.size > 0 and member.mode == mode, f"mode/size: {name}")
            stream = archive.extractfile(member)
            header = stream.read(4096)
            if name == "bin/sbxr" or name.endswith((library, "sbxr-keychain-helper")):
                if darwin:
                    require(header[:8] == bytes.fromhex("cffaedfe0c000001"), f"not Mach-O arm64: {name}")
                    if name.endswith(library):
                        require(int.from_bytes(header[12:16], "little") == 8, f"not MH_BUNDLE: {name}")
                else:
                    machine = 62 if arch == "amd64" else 183
                    require(header[:6] == b"\x7fELF\x02\x01" and int.from_bytes(header[18:20], "little") == machine, f"ELF target: {name}")
            if name.endswith("/kernel"):
                if arch == "arm64":
                    require(header[56:60] == b"ARM\x64", "arm64 kernel header")
                else:
                    require(header[:4] == b"\x7fELF" and header[18:20] == b"\x3e\x00", "amd64 kernel header")
            if name.endswith("/root.ext4"):
                require(header[1080:1082] == b"\x53\xef", "ext4 header")
            if name.endswith("/initramfs.cpio"):
                require(header[:6] == b"070701", "initramfs cpio header")
            h = hashlib.sha256(header)
            for chunk in iter(lambda: stream.read(1024 * 1024), b""):
                h.update(chunk)
            staged = binary if name == "bin/sbxr" else stage / name
            with staged.open("rb") as f:
                require(not staged.is_symlink() and digest(f) == h.hexdigest(), f"payload digest: {name}")
            if name.endswith("sbxr-keychain-helper"):
                require(h.hexdigest() == os.environ["SBXR_KEYCHAIN_HELPER_SHA256_DARWIN_ARM64"], "helper pin")
            if name.endswith("manifest.json"):
                manifest = json.loads(staged.read_text())
                require(manifest["arch"] == arch and manifest["kernel_format"] == ("raw" if arch == "arm64" else "elf"), "image target")
                env = os.environ
                release = f"{env['KERNEL_VERSION']}-{env['KERNEL_REVISION']}"
                source_url = f"https://github.com/albertsko/sbxr/releases/download/{env['KERNEL_RELEASE_TAG']}/sbxr-kernel-v{release}-source.tar.gz"
                with (staged.parent / "kernel").open("rb") as kernel:
                    expected = {
                        "kernel_payload_sha256": digest(kernel), "kernel_release": release,
                        "kernel_version": env["KERNEL_VERSION"], "kernel_revision": env["KERNEL_REVISION"],
                        "kernel_archive_sha256": env[f"KERNEL_ARCHIVE_SHA256_{arch.upper()}"],
                        "kernel_source_sha256": env["KERNEL_SOURCE_SHA256"],
                        "kernel_source_archive_url": source_url,
                        "kernel_source_archive_sha256": env["KERNEL_SOURCE_ARCHIVE_SHA256"],
                    }
                require(all(manifest[k] == v for k, v in expected.items())
                        and re.fullmatch(r"[0-9a-f]{64}", manifest["kernel_config_sha256"]), "kernel provenance")
                notice = (staged.parent / "kernel-NOTICE.txt").read_text()
                require(all(s in notice for s in ("GPL-2.0-only", release, source_url, env["KERNEL_SOURCE_ARCHIVE_SHA256"])),
                        "kernel corresponding source notice")
                require(manifest["ubuntu_image"] == os.environ["UBUNTU_IMAGE"]
                        and manifest["ubuntu_snapshot"] == os.environ["UBUNTU_SNAPSHOT"]
                        and re.fullmatch(r"[0-9a-f]{64}", manifest["rootfs_tar_sha256"])
                        and re.fullmatch(r"sha256:[0-9a-f]{64}", manifest["rootfs_oci_digest"]), "image provenance")
            if name.endswith(library) and not darwin:
                inspect_linux(staged, arch)
    require(not remaining, f"missing members: {remaining}")


dist = Path(sys.argv[1])
version = sys.argv[2]
require(re.fullmatch(r"[0-9][0-9A-Za-z.+-]*", version), "invalid version")
archives = {}
artifacts = json.loads((dist / "artifacts.json").read_text())
for target in ("darwin-arm64", "linux-amd64", "linux-arm64"):
    archive = dist / f"sbxr_{version}_{target.replace('-', '_')}.tar.gz"
    binaries = [Path(a["path"]) for a in artifacts if a["type"] == "Binary"
                and a["name"] == "bin/sbxr" and f'{a["goos"]}-{a["goarch"]}' == target]
    require(len(binaries) == 1, f"missing or duplicate build: {target}")
    check(archive, target, binaries[0])
    with archive.open("rb") as f:
        archives[archive.name] = digest(f)
checksums = sorted((dist / "checksums.txt").read_text().splitlines())
require(checksums == sorted(f"{sha}  {name}" for name, sha in archives.items()), "checksum list mismatch")
require(set(archives) == {p.name for p in dist.glob("*.tar.gz")}, "unexpected archives")
print(json.dumps(archives, indent=2, sort_keys=True))
