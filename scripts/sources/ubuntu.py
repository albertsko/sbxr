"""Collect Ubuntu source packages or verify the entire archive offline."""

import argparse
import hashlib
import json
import lzma
import re
import subprocess
import tempfile
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path


MIRROR = "https://archive.ubuntu.com/ubuntu/"
SUITES = ("resolute", "resolute-updates", "resolute-security")
DOCKER = {"containerd.io", "docker-ce", "docker-ce-cli", "docker-buildx-plugin", "docker-compose-plugin"}

# Ubuntu Archive Automatic Signing Key (2018). Pin the binary key, not keyserver armor.
SIGNER = "F6ECB3762474EDA9D21B7022871920D1991BC93C"
KEY_SHA256 = "aff7b0bd431039349cfd2b8e97e722f360f61dd02f1c2087f911d80c5bd57614"


def check(ok, detail):
    if not ok:
        raise ValueError(detail)


def sha(path):
    digest = hashlib.sha256()
    with path.open("rb") as stream:
        while chunk := stream.read(1024 * 1024):
            digest.update(chunk)
    return digest.hexdigest()


def download(url, path, limit):
    subprocess.run([
        "curl", "-q", "-fsS", "--proto", "=https", "--connect-timeout", "12",
        "--max-time", "100", "--retry", "3", "--retry-all-errors",
        "--max-filesize", str(limit), "-o", str(path), url,
    ], check=True, timeout=240)


class Archive:
    def __init__(self, root, verify):
        check(not root.is_symlink(), f"unexpected symlink: {root}")
        self.root = root.resolve()
        self.verify = verify
        self.hashes = {}
        if not verify:
            self.root.mkdir(parents=True, exist_ok=True)
        self.files = set()
        for path in self.root.rglob("*"):
            check(not path.is_symlink(), f"unexpected symlink: {path}")
            if not path.is_dir():
                check(path.is_file(), f"unexpected file type: {path}")
                self.files.add(path.relative_to(self.root))

    def record(self, name, data):
        path = self.root / name
        if not self.verify and not path.exists():
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(data)
        check(path.read_bytes() == data, f"content mismatch: {path}")
        self.hashes[Path(name)] = hashlib.sha256(data).hexdigest()

    def fetch(self, name, size=None, digest=None):
        path = self.root / name
        if not self.verify and not path.exists():
            path.parent.mkdir(parents=True, exist_ok=True)
            with tempfile.TemporaryDirectory(dir=path.parent) as tmp:
                target = Path(tmp) / "download"
                if name == Path("ubuntu.gpg"):
                    key = Path(tmp) / "key.asc"
                    download("https://keyserver.ubuntu.com/pks/lookup?op=get&search=0x" + SIGNER, key, 2000000)
                    subprocess.run(["gpg", "--no-options", "--homedir", tmp, "--batch", "--dearmor",
                                    "-o", target, key], check=True, timeout=30)
                else:
                    download(MIRROR + str(name), target, size or 2000000)
                if digest:
                    check(sha(target) == digest, f"download checksum mismatch: {name}")
                target.replace(path)
        if size is not None:
            check(path.stat().st_size == size, f"size mismatch: {name}")
        actual = sha(path)
        check(not digest or actual == digest, f"checksum mismatch: {name}")
        self.hashes[name] = actual
        return path

    def finish(self):
        extra = self.files - self.hashes.keys() - {Path("SHA256SUMS")}
        check(not extra, f"unexpected archive files: {sorted(extra)}")
        sums = "".join(f"{digest}  {name}\n" for name, digest in sorted(self.hashes.items()))
        self.record("SHA256SUMS", sums.encode())


def inventory(path, arch, image):
    packages = {}
    for line in path.read_text().splitlines():
        row = line.split("\t")
        check(len(row) == 8 and all(row), f"invalid row in {path}: {line}")
        name, platform, version, source, release, notice, checksum, digest = row
        check(platform in (arch, "all") and digest == image, f"wrong image: {line}")
        check(name not in packages, f"duplicate package: {name}")
        check((notice, checksum) == ("missing", "-") or
              (notice == f"usr/share/doc/{name}/copyright" and re.fullmatch("[a-f0-9]{64}", checksum)), line)
        if name in DOCKER or source in DOCKER:
            check(name in DOCKER and (name, version) == (source, release), f"unexpected Docker source: {line}")
        packages[name] = (source, release)
    check(DOCKER < packages.keys(), f"incomplete inventory: {path}")
    return packages


def images(inputs, archive, report):
    def evidence(name):
        path = inputs / name
        archive.record(Path("evidence") / name, path.read_bytes())
        return archive.root / "evidence" / name

    index = evidence("docker-index/index.json")
    report["index"] = "sha256:" + sha(index)
    manifests = json.loads(index.read_bytes())["manifests"]
    check(len(manifests) == 2, "expected two image manifests")
    check(manifests[0]["digest"] != manifests[1]["digest"], "duplicate image digest")
    pairs = set()
    for manifest in manifests:
        platform = manifest["platform"]
        arch = platform["architecture"]
        check(platform["os"] == "linux" and arch in ("amd64", "arm64") and arch not in report["images"],
              f"unexpected platform: {platform}")
        prefix = f"image-{arch}/sbxr-docker."
        image = evidence(prefix + "digest").read_text().strip()
        check(re.fullmatch("sha256:[a-f0-9]{64}", image) and image == manifest["digest"],
              f"image digest mismatch: {arch}")
        tsv = evidence(prefix + "sources.tsv")
        packages = inventory(tsv, arch, image)
        pairs.update(packages.values())
        report["images"][arch] = dict(digest=image, sources_sha256=sha(tsv), ubuntu_rows=len(packages) - len(DOCKER))
    report["excluded_docker"] = sorted(pair for pair in pairs if pair[0] in DOCKER)
    return pairs.difference(report["excluded_docker"])


def fields(text):
    return dict(re.findall(r"^([\w-]+): (.*)$", text, re.M))


def checksums(text):
    rows = re.search(r"^Checksums-Sha256: *\n((?: [^\n]+\n?)+)", text, re.M)
    check(rows, "missing Checksums-Sha256")
    result = {}
    for row in rows[1].splitlines():
        digest, size, name = row.split()
        check(re.fullmatch("[a-f0-9]{64}", digest) and re.fullmatch(r"[\w+~.-]+", name)
              and name not in {".", ".."} and name not in result, row)
        result[name] = (int(size), digest)
    return result


def signed_index(archive, ring, suite, report):
    base = Path("dists") / suite
    release = archive.fetch(base / "InRelease")
    # Parse only the plaintext emitted by gpgv, never an unsigned prefix or suffix.
    with tempfile.TemporaryDirectory() as home:
        result = subprocess.run([
            "gpgv", "--homedir", home, "--keyring", ring, "--status-fd", "2",
            "--output", "-", release,
        ], capture_output=True, timeout=30)
    signers = re.findall(rb"^\[GNUPG:\] VALIDSIG (\w+)", result.stderr, re.M)
    check(result.returncode == 0 and signers == [SIGNER.encode()], f"invalid Ubuntu signature: {release}")
    text = result.stdout.decode()
    metadata = fields(text)
    check(metadata["Suite"] == suite and metadata["Origin"] == "Ubuntu", f"wrong release: {suite}")
    (digest, size), = re.findall(r"^ +([a-f0-9]{64}) +(\d+) main/source/Sources\.xz$", text, re.M)
    source = archive.fetch(base / "main/source/Sources.xz", int(size), digest)
    report["suites"][suite] = dict(date=metadata["Date"], inrelease=sha(release), index=digest)
    return lzma.decompress(source.read_bytes()).decode().strip().split("\n\n")


def sources(archive, want, report):
    ring = archive.fetch(Path("ubuntu.gpg"), digest=KEY_SHA256)
    packages = {}
    files = {}
    for suite in SUITES:
        for paragraph in signed_index(archive, ring, suite, report):
            data = fields(paragraph)
            pair = data["Package"], data["Version"]
            if pair not in want:
                continue
            directory = Path(data["Directory"])
            check(directory.parts[:2] == ("pool", "main") and ".." not in directory.parts, directory)
            entries = checksums(paragraph)
            record = packages.setdefault(pair, (directory, entries, []))
            check(record[:2] == (directory, entries), f"conflicting source records: {pair}")
            record[2].append(suite)
            for name, spec in entries.items():
                path = directory / name
                check(files.setdefault(path, spec) == spec, f"conflicting checksums: {path}")
    check(packages.keys() == want, f"missing Ubuntu sources: {sorted(want - packages.keys())}")
    report.update(sources=len(want), files=len(files), bytes=sum(v[0] for v in files.values()))
    with ThreadPoolExecutor(5) as pool:
        list(pool.map(lambda p: archive.fetch(p, *files[p]), sorted(files)))

    lines = ["source\tversion\tsuites\tpath\tbytes\tsha256"]
    for pair, (directory, entries, suites) in sorted(packages.items()):
        descriptor, = [name for name in entries if name.endswith(".dsc")]
        text = (archive.root / directory / descriptor).read_text()
        data = fields(text)
        check((data["Source"], data["Version"]) == pair, f"descriptor mismatch: {pair}")
        check(checksums(text) == {k: v for k, v in entries.items() if k != descriptor}, descriptor)
        for name, (size, digest) in sorted(entries.items()):
            lines.append("\t".join((*pair, ",".join(suites), str(directory / name), str(size), digest)))
    archive.record("sources.tsv", ("\n".join(lines) + "\n").encode())


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--verify", action="store_true", help="read only, without downloading missing files")
    parser.add_argument("inputs", type=Path)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    archive = Archive(args.output, args.verify)
    report = dict(mirror=MIRROR, signer=SIGNER, images={}, suites={})
    want = images(args.inputs, archive, report)
    sources(archive, want, report)
    archive.record("verification.json", (json.dumps(report, indent=2, sort_keys=True) + "\n").encode())
    archive.finish()
    print(report["index"], report["files"], report["bytes"], archive.hashes[Path("SHA256SUMS")])


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, KeyError, TypeError, lzma.LZMAError, subprocess.SubprocessError) as error:
        raise SystemExit(f"image-sources: {error}") from None
