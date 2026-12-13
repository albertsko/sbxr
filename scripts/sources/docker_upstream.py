"""Resolve the revisions and dependencies observed in Docker's installed programs."""

import hashlib
import json
import os
import re
import shutil
import subprocess
import tarfile
import tempfile
import zipfile
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path, PurePosixPath
from urllib.parse import urlencode


REPOS = {
    "cli": "docker/cli",
    "engine": "moby/moby",
    "buildx": "docker/buildx",
    "compose": "docker/compose",
    "containerd": "containerd/containerd",
    "runc": "opencontainers/runc",
    "tini": "krallin/tini",
}
NOTICE = re.compile(r"(license|licence|notice|copying|copyright|authors|patents|unlicense|third.party)", re.I)


def api(endpoint):
    return json.loads(subprocess.check_output(["gh", "api", "--method", "GET", "repos/" + endpoint], timeout=120))


def git_id(kind, data):
    return hashlib.sha1(f"{kind} {len(data)}\0".encode() + data).digest()


def tree_id(entries):
    # Git sorts directory names as if they end with a slash.
    records = {}
    for name, value in entries.items():
        if isinstance(value, dict):
            records[name + b"/"] = b"40000 " + name + b"\0" + tree_id(value)
            continue
        mode, digest = value
        records[name] = mode + b" " + name + b"\0" + digest
    return git_id("tree", b"".join(records[k] for k in sorted(records)))


def git_entry(entries, path, member, tar):
    *dirs, filename = path.encode().split(b"/")
    for directory in dirs:
        entries = entries.setdefault(directory, {})
    if filename in entries or not (member.isfile() or member.issym()):
        raise ValueError(path)
    mode = b"100755" if member.mode & 0o111 else b"100644"
    if member.issym():
        mode = b"120000"
    content = member.linkname.encode() if member.issym() else tar.extractfile(member).read()
    entries[filename] = mode, git_id("blob", content)
    return content


def source(out, project, repo, tag, observed):
    if not re.fullmatch(r"[\w.-]+", tag):
        raise ValueError(tag)
    commit = api(f"{repo}/commits/{tag}")
    rev = commit["sha"]
    if observed is None:
        observed = rev
    if not re.fullmatch("[0-9a-f]{40}", rev) or not rev.startswith(observed):
        raise ValueError((repo, tag, observed, rev))
    if len(observed) < 40 and api(f"{repo}/commits/{observed}")["sha"] != rev:
        raise ValueError((repo, observed))
    url = f"https://codeload.github.com/{repo}/tar.gz/{rev}"
    archive = out / "sources" / f"{project}-{rev}.tar.gz"
    subprocess.run(["curl", "-q", "--proto", "=https", "-fsSL", "--retry", "3", url, "-o", archive],
                   check=True, timeout=240)
    notices, modules, recipes, entries = {}, {}, [], {}
    with tarfile.open(archive) as tar:
        if tar.pax_headers.get("comment") != rev:
            raise ValueError(url)
        for member in tar:
            if member.isdir():
                continue
            _, path = member.name.split("/", 1)
            content = git_entry(entries, path, member, tar)
            if member.issym():
                continue
            if path == "vendor/modules.txt":
                for line in content.decode().splitlines():
                    if line.startswith("# ") and len(line.split()) >= 3:
                        _, name, version, *_ = line.split()
                        if version.startswith("v"):
                            modules[name] = version
            if project == "packaging" and path.endswith("/deb/rules"):
                recipes.append(path)
            if NOTICE.match(PurePosixPath(path).name):
                notices[path] = save_notice(out, content)
    if tree_id(entries).hex() != commit["commit"]["tree"]["sha"]:
        raise ValueError(f"{archive} does not match the upstream Git tree")
    if "LICENSE" not in notices:
        raise ValueError(f"{repo} has no LICENSE")
    record = dict(repo=repo, ref=tag, revision=rev, tree=commit["commit"]["tree"]["sha"], url=url,
                  archive=str(archive.relative_to(out)), notices=notices)
    if project == "packaging":
        required = {f"pkg/{p}/deb/rules" for p in ("docker-cli", "docker-engine", "buildx", "compose", "containerd")}
        if required.difference(recipes):
            raise ValueError(required.difference(recipes))
        record["recipes"] = sorted(required)
        record["selection"] = "Public recipe snapshot, not verified as the exact package build."
    return record, modules


def save_notice(out, data):
    # Keep upstream names in the mapping, not on the host filesystem.
    path = Path("notices") / hashlib.sha256(data).hexdigest()
    (out / path).write_bytes(data)
    return str(path)


def download_module(out, key):
    name, version, checksum = key
    if not re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9._/-]*", name) or not re.fullmatch(r"v[\w.+-]+", version):
        raise ValueError(key)
    # Do not let image metadata choose a VCS host or bypass Go's checksum database.
    env = dict(os.environ, GOPROXY="https://proxy.golang.org", GOPRIVATE="", GONOPROXY="none",
               GOSUMDB="sum.golang.org", GONOSUMDB="none", GOFLAGS="", GOENV="off")
    with tempfile.TemporaryDirectory() as work:
        result = subprocess.run(["go", "mod", "download", "-json", name + "@" + version], cwd=work, env=env,
                                capture_output=True, timeout=180)
    item = json.loads(result.stdout)
    if result.returncode:
        raise ValueError(item.get("Error", result.stderr.decode()))
    if checksum and item["Sum"] != checksum:
        raise ValueError((key, item["Sum"]))
    path = Path("modules") / (hashlib.sha256(item["Sum"].encode()).hexdigest() + ".zip")
    shutil.copyfile(item["Zip"], out / path)
    notices = {}
    with zipfile.ZipFile(out / path) as archive:
        for member in archive.infolist():
            if not member.is_dir() and NOTICE.match(PurePosixPath(member.filename).name):
                notices[member.filename] = save_notice(out, archive.read(member))
    return dict(archive=str(path), sum=item["Sum"], notices=notices)


def dependencies(out, rows, sources, vendors, pool):
    downloads, modules = {}, {}
    for row in rows:
        info = json.loads((out / row["build_info"]).read_text())
        project = row["project"]
        row["modules"] = []
        if "GoVersion" in info:
            row["toolchain"] = info["GoVersion"]
        for dep in info.get("Deps", []):
            actual = dep.get("Replace", dep)
            name, version = actual["Path"], actual.get("Version", "")
            key = f"{project}:{name}@{version}"
            row["modules"].append(key)
            if key in modules:
                continue
            prefix = "vendor/" + dep["Path"] + "/"
            notices = {p: n for p, n in sources[project]["notices"].items()
                       if p.startswith(prefix) and "/" not in p[len(prefix):]}
            if actual is dep and vendors[project].get(name) == version and notices:
                modules[key] = dict(archive=sources[project]["archive"], notices=notices)
                continue
            identity = (name, version, actual.get("Sum"))
            if identity not in downloads:
                downloads[identity] = pool.submit(download_module, out, identity)
            modules[key] = downloads[identity]
    for key, record in modules.items():
        if not isinstance(record, dict):
            modules[key] = record.result()
    (out / "dependencies.json").write_text(json.dumps(modules, indent=2) + "\n")
    return [key for key, record in modules.items() if not record["notices"]]


def collect(out, projects, rows, created):
    for folder in ("sources", "notices", "modules"):
        (out / folder).mkdir()
    print("Resolving source revisions and Docker packaging recipes", flush=True)
    query = urlencode({"until": created, "per_page": 1}) if created else "per_page=1"
    recipe = api("docker/packaging/commits?" + query)[0]["sha"]
    requests = {p: (REPOS[p], tag, rev) for p, (tag, rev) in projects.items()}
    requests["packaging"] = ("docker/packaging", recipe, recipe)
    for row in rows:
        info = json.loads((out / row["build_info"]).read_text())
        if go := info.get("GoVersion"):
            if not re.fullmatch(r"go\d+\.\d+\.\d+", go):
                raise ValueError(go)
            requests[go] = ("golang/go", go, None)
    sources, vendors = {}, {}
    with ThreadPoolExecutor(max_workers=6) as pool:
        futures = {p: pool.submit(source, out, p, *args) for p, args in requests.items()}
        for project, future in futures.items():
            sources[project], vendors[project] = future.result()
        print("Resolving installed Go dependencies", flush=True)
        missing = dependencies(out, rows, sources, vendors, pool)
    (out / "limitations.txt").write_text(
        "Embedded revisions and upstream tags are not reproducible build proofs. CLI and Tini use short Git IDs.\n"
        f"docker/packaging is a candidate as of {created or 'retrieval'}, not verified as the exact recipe or patch set.\n"
        "CLI has no embedded module list. Its vendor tree and notices are included, not a linked module inventory.\n"
        "Notice discovery uses filenames. Native dependencies and license text in source headers need separate review.\n"
        "Modules with no separate notice found:\n" + "".join(key + "\n" for key in missing)
    )
    return sources
