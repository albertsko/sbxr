"""Attribute installed Docker binaries without extracting or running image programs."""

import gzip
import hashlib
import io
import json
import posixpath
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
from pathlib import Path, PurePosixPath

from docker_upstream import collect


# Package, source project, Go main package (Tini is a C binary).
FILES = {
    "usr/bin/docker": ("docker-ce-cli", "cli", "docker/cli/cmd/docker"),
    "usr/bin/dockerd": ("docker-ce", "engine", "moby/moby/v2/cmd/dockerd"),
    "usr/bin/docker-proxy": ("docker-ce", "engine", "moby/moby/v2/cmd/docker-proxy"),
    "usr/libexec/docker/docker-init": ("docker-ce", "tini", None),
    "usr/libexec/docker/cli-plugins/docker-buildx": ("docker-buildx-plugin", "buildx", "docker/buildx/cmd/buildx"),
    "usr/libexec/docker/cli-plugins/docker-compose": ("docker-compose-plugin", "compose", "docker/compose/v5/cmd"),
    "usr/bin/containerd": ("containerd.io", "containerd", "containerd/containerd/v2/cmd/containerd"),
    "usr/bin/containerd-shim-runc-v2": ("containerd.io", "containerd", "containerd/containerd/v2/cmd/containerd-shim-runc-v2"),
    "usr/bin/ctr": ("containerd.io", "containerd", "containerd/containerd/v2/cmd/ctr"),
    "usr/bin/runc": ("containerd.io", "runc", "opencontainers/runc"),
}
PACKAGES = {pkg for pkg, _, _ in FILES.values()}
STATUS = "var/lib/dpkg/status"
TRIPLE = {"arm64": "aarch64-linux-gnu", "amd64": "x86_64-linux-gnu"}
NATIVE = {"libc6": "glibc", "libseccomp2": "libseccomp", "libsystemd0": "systemd"}
LINKS = {"lib", "lib64", "usr/lib64/ld-linux-x86-64.so.2", "usr/lib/ld-linux-aarch64.so.1"}
WANTED = set(FILES) | {STATUS} | {
    path for pkg in PACKAGES
    for path in (f"var/lib/dpkg/info/{pkg}.list", f"usr/share/doc/{pkg}/copyright", f"usr/share/doc/{pkg}/changelog.Debian.gz")
} | {f"var/lib/dpkg/info/{pkg}:{arch}.list" for pkg in NATIVE for arch in TRIPLE}
WANTED |= {f"usr/share/doc/{pkg}/copyright" for pkg in NATIVE}
LIBRARY = re.compile(r"usr/lib/(?:x86_64|aarch64)-linux-gnu/(?:ld-linux-[\w-]+|libc|libseccomp|libsystemd)\.so\.[\d.]+")


def check(ok, detail):
    if not ok:
        raise ValueError(detail)


def sha(data):
    return hashlib.sha256(data).hexdigest()


def apply_layer(files, data, digest):
    # Whiteouts only hide lower layers, even when they follow new files.
    updates = {}
    with tarfile.open(fileobj=io.BytesIO(data), mode="r|*") as layer:
        for member in layer:
            path = PurePosixPath(member.name)
            check(not path.is_absolute() and ".." not in path.parts, member.name)
            if path.name.startswith(".wh."):
                target = path.parent
                if path.name != ".wh..wh..opq":
                    target /= path.name[4:]
                for key in list(files):
                    if PurePosixPath(key).is_relative_to(target):
                        del files[key]
                continue
            name = str(path)
            if name in LINKS or LIBRARY.fullmatch(name):
                check(name not in updates and (member.isfile() or member.issym()) and member.size <= 32 << 20, name)
                updates[name] = (member.linkname if member.issym() else layer.extractfile(member).read(), digest)
                continue
            if name in WANTED:
                check(member.isfile() and name not in updates and member.size <= 256 << 20, name)
                check(name not in FILES or member.mode & 0o111, name)
                updates[name] = (layer.extractfile(member).read(), digest)
                continue
            if not member.isdir():
                check(not any(p.startswith(name + "/") for p in WANTED), name)
    files.update(updates)


def image(base, desc, out):
    arch = desc["platform"]["architecture"]
    check((base / "sbxr-docker.digest").read_text().strip() == desc["digest"], arch)
    files = {}
    with tarfile.open(base / "sbxr-docker.tar") as archive:
        def blob(d):
            check(re.fullmatch(r"sha256:[a-f0-9]{64}", d["digest"]), d)
            member = archive.getmember("blobs/sha256/" + d["digest"][7:])
            check(member.isfile() and member.size == d["size"] <= 1 << 30, d)
            data = archive.extractfile(member).read()
            check("sha256:" + sha(data) == d["digest"], d)
            return data

        local = archive.extractfile("index.json").read()
        check(json.loads(local)["manifests"] == [desc], arch)
        (out / "index.json").write_bytes(local)
        raw = blob(desc)
        (out / "manifest.json").write_bytes(raw)
        manifest = json.loads(raw)
        config = json.loads(blob(manifest["config"]))
        check(config["architecture"] == arch and config["os"] == "linux", arch)
        for layer in manifest["layers"]:
            apply_layer(files, blob(layer), layer["digest"])
    return files, config.get("created") or desc.get("annotations", {}).get("org.opencontainers.image.created")


def packages(base, files, out, arch, digest):
    def inventory(kind, package):
        rows = (base / f"sbxr-docker.{kind}.tsv").read_text().splitlines()
        row, = [line.split("\t") for line in rows if line.startswith(package + "\t")]
        return row

    status = files[STATUS][0].decode().split("\n\n")
    versions = {}
    for pkg in sorted(PACKAGES):
        block, = [s for s in status if s.startswith(f"Package: {pkg}\n")]
        fields = dict(line.split(": ", 1) for line in block.splitlines() if not line.startswith(" ") and ": " in line)
        check(fields["Architecture"] == arch and fields["Status"] == "install ok installed", pkg)
        (out / f"{pkg}.status").write_text(block + "\n")
        versions[pkg] = fields["Version"]
        log = files[f"usr/share/doc/{pkg}/changelog.Debian.gz"][0]
        with gzip.GzipFile(fileobj=io.BytesIO(log)) as stream:
            text = stream.read(1 << 20).decode()
        check(text.startswith(f"{pkg} ({versions[pkg]}) "), pkg)
        (out / f"{pkg}.changelog.Debian.gz").write_bytes(log)
        row = [pkg, arch, versions[pkg]]
        check(inventory("packages", pkg) == row, pkg)
        path = f"usr/share/doc/{pkg}/copyright"
        notice = ["missing", "-"]
        if path in files:
            data = files[path][0]
            (out / f"{pkg}.copyright").write_bytes(data)
            notice = [path, sha(data)]
        check(inventory("sources", pkg) == row + [pkg, versions[pkg], *notice, digest], pkg)
        listing = files[f"var/lib/dpkg/info/{pkg}.list"][0]
        (out / f"{pkg}.list").write_bytes(listing)
        paths = {p[1:] for p in listing.decode().splitlines() if p.startswith(("/usr/bin/", "/usr/libexec/"))}
        paths -= {"usr/libexec/docker", "usr/libexec/docker/cli-plugins"}
        check(paths == {p for p, spec in FILES.items() if spec[0] == pkg}, (pkg, paths))
    return versions


def library(files, arch, name):
    # Follow only image links. Resolve bare SONAMEs in Ubuntu's multiarch directory.
    path = name[1:] if name.startswith("/") else f"usr/lib/{TRIPLE[arch]}/{name}"
    links = {}
    for _ in range(8):
        prefix, _, suffix = path.partition("/")
        key = prefix if prefix in ("lib", "lib64") else path
        data, layer = files[key]
        if isinstance(data, bytes):
            check(key == path and LIBRARY.fullmatch(path), path)
            break
        links[key] = data
        path = posixpath.normpath(posixpath.join(posixpath.dirname(key), data)).lstrip("/")
        if key == prefix:
            path += "/" + suffix
    else:
        raise ValueError(f"library link loop: {name}")
    check(data[:6] == b"\x7fELF\x02\x01" and int.from_bytes(data[18:20], "little") == {"amd64": 62, "arm64": 183}[arch], path)
    owner, = [pkg for pkg in NATIVE if "/" + path in files[f"var/lib/dpkg/info/{pkg}:{arch}.list"][0].decode().splitlines()]
    expected = {"libseccomp.so.2": "libseccomp2", "libsystemd.so.0": "libsystemd0"}.get(name, "libc6")
    check(owner == expected, name)
    return dict(path="/" + path, links=links, sha256=sha(data), layer=layer, package=owner,
                evidence=f"{arch}/{owner}.source.tsv")


def native_packages(base, files, out, arch, digest):
    rows = (base / "sbxr-docker.sources.tsv").read_text().splitlines()
    status = files[STATUS][0].decode().split("\n\n")
    for pkg, source in NATIVE.items():
        block, = [s for s in status if s.startswith(f"Package: {pkg}\n")]
        fields = dict(line.split(": ", 1) for line in block.splitlines() if not line.startswith(" ") and ": " in line)
        check(fields["Architecture"] == arch and fields["Status"] == "install ok installed", pkg)
        check(fields["Source"].split()[0] == source, pkg)
        notice = f"usr/share/doc/{pkg}/copyright"
        row, = [line for line in rows if line.startswith(pkg + "\t")]
        check(row.split("\t") == [pkg, arch, fields["Version"], source, fields["Version"], notice,
                                  sha(files[notice][0]), digest], pkg)
        (out / f"{pkg}.source.tsv").write_text(row + "\n")
        (out / f"{pkg}.status").write_text(block + "\n")
        (out / f"{pkg}.list").write_bytes(files[f"var/lib/dpkg/info/{pkg}:{arch}.list"][0])
        (out / f"{pkg}.copyright").write_bytes(files[notice][0])


def native_imports(helper, files, data, out, arch):
    with tempfile.TemporaryFile(dir=out) as binary:
        binary.write(data)
        binary.seek(0)
        imports = json.loads(subprocess.check_output([helper], stdin=binary))
    names = imports["needed"] or []
    if imports["interpreter"]:
        names = [imports["interpreter"], *names]
    return {name: library(files, arch, name) for name in names}


def inspect(data, arch, path, version, out):
    _, project, main = FILES[path]
    check(data[:6] == b"\x7fELF\x02\x01" and int.from_bytes(data[18:20], "little") == {"amd64": 62, "arm64": 183}[arch], path)
    if project == "tini":
        stamp, = re.findall(rb"tini version (\d+\.\d+\.\d+) - git\.([a-f0-9]{7,40})\x00", data)
        return "v" + stamp[0].decode(), stamp[1].decode(), {"stamp": "tini version %s - git.%s" % tuple(v.decode() for v in stamp)}

    with tempfile.NamedTemporaryFile(dir=out) as binary:
        binary.write(data)
        binary.flush()
        info = json.loads(subprocess.check_output(["go", "version", "-m", "-json", binary.name]))
    settings = {s["Key"]: s.get("Value", "") for s in info["Settings"]}
    check(info["Path"] == "github.com/" + main and settings["GOOS"] == "linux" and settings["GOARCH"] == arch, path)
    tag = "v" + version.split(":")[-1].split("-")[0]
    if project == "cli":
        flags = settings["-ldflags"]
        check(f'version.Version={tag[1:]}"' in flags, flags)
        revision, = re.findall(r'version.GitCommit=([a-f0-9]{7,40})"', flags)
        return tag, revision, info

    check(settings["vcs.modified"] == "false" and re.fullmatch("[a-f0-9]{40}", settings["vcs.revision"]), path)
    if project == "engine":
        tag = "docker-" + tag
    if project == "runc":
        tag = info["Main"]["Version"]
    check(project == "engine" or tag == info["Main"]["Version"], path)
    return tag, settings["vcs.revision"], info


def retain(base, out):
    index = (base / "docker-index/index.json").read_bytes()
    (out / "index.json").write_bytes(index)
    descriptors = json.loads(index)["manifests"]
    check(sorted((d["platform"]["os"], d["platform"]["architecture"]) for d in descriptors)
          == [("linux", "amd64"), ("linux", "arm64")], "expected both Linux platforms")
    rows, projects, dates = [], {}, []
    helper = out.resolve() / "inspect-elf"
    subprocess.run(["go", "build", "-o", helper, Path(__file__).with_name("docker_elf.go")], check=True)
    for desc in descriptors:
        arch = desc["platform"]["architecture"]
        print(f"Inspecting {arch}", flush=True)
        folder = base / f"image-{arch}"
        dest = out / arch
        dest.mkdir()
        files, created = image(folder, desc, dest)
        if created:
            dates.append(created)
        versions = packages(folder, files, dest, arch, desc["digest"])
        native_packages(folder, files, dest, arch, desc["digest"])
        for path, (pkg, project, _) in FILES.items():
            data, layer = files[path]
            tag, observed, info = inspect(data, arch, path, versions[pkg], dest)
            check(projects.setdefault(project, (tag, observed)) == (tag, observed), project)
            evidence = dest / (Path(path).name + ".json")
            evidence.write_text(json.dumps(info, indent=2) + "\n")
            rows.append(dict(arch=arch, manifest=desc["digest"], layer=layer, package=pkg, version=versions[pkg],
                             path="/" + path, sha256=sha(data), project=project, observed=observed,
                             native=native_imports(helper, files, data, dest, arch), build_info=str(evidence.relative_to(out))))
        del files
    helper.unlink()
    sources = collect(out, projects, rows, min(dates, default=None))
    report = dict(index="sha256:" + sha(index), sources=sources, binaries=rows)
    (out / "mapping.json").write_text(json.dumps(report, indent=2) + "\n")
    paths = sorted(p for p in out.rglob("*") if p.is_file())
    with (out / "SHA256SUMS").open("w") as receipt:
        for path in paths:
            with path.open("rb") as f:
                print(hashlib.file_digest(f, "sha256").hexdigest(), path.relative_to(out), sep="  ", file=receipt)


if __name__ == "__main__":
    base, target = map(Path, sys.argv[1:])
    target.parent.mkdir(parents=True, exist_ok=True)
    check(not target.exists() or not any(target.iterdir()), f"output not empty: {target}")
    stage = Path(tempfile.mkdtemp(dir=target.parent))
    try:
        retain(base, stage)
        stage.replace(target)
    finally:
        if stage.exists():
            shutil.rmtree(stage)
