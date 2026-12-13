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
HEADER = re.compile(rb"(?:\s*(?://[^\n]*|/\*.*?\*/|#[^\n]*))+", re.S)
ATTRIBUTION = re.compile(rb"copyright|SPDX-License-Identifier|all rights reserved|licensed under", re.I)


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
    notices, modules, recipes, entries, headers = {}, {}, [], {}, {}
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
            header_notice(headers, path, content)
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
    record["headers"] = save_headers(out, project, headers)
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


def header_notice(headers, path, data):
    if not path.endswith((".go", ".c", ".h", ".cc", ".cpp", ".s", ".S", ".sh", ".py", ".rs")):
        return
    header = HEADER.match(data)
    if header and ATTRIBUTION.search(header[0]):
        headers.setdefault(header[0], []).append(path)


def save_headers(out, label, headers):
    path = Path("headers") / (label + ".json")
    index = {save_notice(out, data): names for data, names in headers.items()}
    (out / path).write_text(json.dumps(index, indent=2) + "\n")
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
    notices, headers = {}, {}
    with zipfile.ZipFile(out / path) as archive:
        for member in archive.infolist():
            if member.is_dir():
                continue
            data = archive.read(member)
            header_notice(headers, member.filename, data)
            if NOTICE.match(PurePosixPath(member.filename).name):
                notices[member.filename] = save_notice(out, data)
    return dict(archive=str(path), sum=item["Sum"], notices=notices, headers=save_headers(out, path.stem, headers))


def dependencies(out, rows, sources, vendors, pool):
    downloads, modules = {}, {}
    for row in rows:
        info = json.loads((out / row["build_info"]).read_text())
        project = row["project"]
        row["modules"] = []
        if "GoVersion" in info:
            row["toolchain"] = info["GoVersion"]
        deps = info.get("Deps", [])
        row["module_basis"] = "embedded" if deps else "none"
        if project == "cli" and not deps:
            if not vendors[project]:
                raise ValueError("CLI is missing its vendor module inventory")
            row["module_basis"] = "vendor/modules.txt (declared, not proof of linkage)"
            deps = [{"Path": name, "Version": version} for name, version in vendors[project].items()]
        for dep in deps:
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
                modules[key] = dict(archive=sources[project]["archive"], notices=notices, headers=sources[project]["headers"])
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


def plugin_recipe(out, project, upstream, rows):
    # Docker's packaging release number is distinct from the Debian revision.
    prefix = f"{project}/{upstream['ref']}-"
    refs = api(f"docker/packaging/git/matching-refs/tags/{prefix}")
    tags = [r for r in refs if re.fullmatch(re.escape("refs/tags/" + prefix) + r"\d+", r["ref"])]
    if len(tags) != 1:
        return {"selection": "No unique matching packaging release", "tags": [r["ref"] for r in tags]}
    tag = tags[0]["ref"].removeprefix("refs/tags/")
    revision = tags[0]["object"]["sha"]
    release = api(f"docker/packaging/releases/tags/{tag}")
    folder = out / "releases" / project
    folder.mkdir(parents=True)
    files = {}
    for asset in release["assets"]:
        name = asset["name"]
        if name not in ("metadata.env", "packages.txt", "release-metadata.json"):
            continue
        url = f"https://github.com/docker/packaging/releases/download/{tag}/{name}"
        data = subprocess.check_output(["curl", "-q", "--proto", "=https", "-fsSL", "--retry", "3", url], timeout=120)
        if "sha256:" + hashlib.sha256(data).hexdigest() != asset["digest"]:
            raise ValueError(url)
        (folder / name).write_bytes(data)
        files[name] = data.decode()
    metadata = dict(line.split("=", 1) for line in files["metadata.env"].splitlines() if "=" in line)
    if metadata["COMMIT"] != upstream["revision"] or metadata["VERSION"] != upstream["ref"]:
        raise ValueError(tag)
    builds = json.loads(files["release-metadata.json"])[f"release-{project}"]
    for row in rows:
        if row["project"] != project:
            continue
        build = builds[f"buildx.build.provenance/linux/{row['arch']}"]
        if build["invocation"]["environment"]["github_workflow_sha"] != revision:
            raise ValueError(f"{tag}: packaging workflow revision mismatch")
        file = f"{row['package']}_{row['version']}_{row['arch']}.deb"
        if file not in files["packages.txt"].split():
            raise ValueError(file)
    record, _ = source(out, "packaging-" + project, "docker/packaging", revision, revision)
    record.update(release=release["html_url"], published=release["published_at"], tag=tag,
                  selection="Workflow SHA, source revision and Debian filenames match. Installed payload hashes not proven.")
    (folder / "release.json").write_text(json.dumps(release, indent=2) + "\n")
    return record


def collect(out, projects, rows, created):
    for folder in ("sources", "notices", "modules", "headers"):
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
        recipes = {p: pool.submit(plugin_recipe, out, p, sources[p], rows) for p in ("buildx", "compose")}
        print("Resolving installed Go dependencies", flush=True)
        missing = dependencies(out, rows, sources, vendors, pool)
        for project, future in recipes.items():
            sources["packaging-" + project] = future.result()
    (out / "limitations.txt").write_text(
        "Embedded revisions and upstream tags are not reproducible build proofs. CLI and Tini use short Git IDs.\n"
        f"docker/packaging is a candidate as of {created or 'retrieval'}, not verified as the exact recipe or patch set.\n"
        "CLI has no embedded module list. Its vendor tree and notices are included, not a linked module inventory.\n"
        "Plugin release evidence does not establish a byte match. Installed changelogs lack packaging commit IDs.\n"
        "Native mapping covers PT_INTERP and direct DT_NEEDED imports against Ubuntu package files, not transitive, static or runtime-loaded code.\n"
        "See the matching Ubuntu source bundle for native sources. Header detection covers leading comments, not all embedded notices.\n"
        "Modules with no separate notice found:\n" + "".join(key + "\n" for key in missing)
    )
    return sources
