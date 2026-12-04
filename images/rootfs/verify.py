"""Check that every entry of the rootfs tar survived mke2fs -d with its metadata.

For each tar member it compares, through one debugfs batch: file type, permission bits including
setuid/setgid/sticky, numeric owner, size, mtime, device numbers, extended attribute names and
sizes, and hardlink identity. It also requires an empty /etc/machine-id and a dot-free /etc/hostname,
so Go resolvers in the guest derive no DNS search domain from the hostname.
"""

import os
import re
import subprocess
import sys
import tarfile

TYPES = {
    tarfile.REGTYPE: "regular",
    tarfile.DIRTYPE: "directory",
    tarfile.SYMTYPE: "symlink",
    tarfile.CHRTYPE: "character special",
    tarfile.BLKTYPE: "block special",
    tarfile.FIFOTYPE: "FIFO",
}

STAT_HEAD = re.compile(r"^Inode: (\d+)\s+Type: (.+?)\s+Mode:\s+(\d+)")
OWNER = re.compile(r"^User:\s+(\d+)\s+Group:\s+(\d+).*Size: (\d+)")
MTIME = re.compile(r"^ mtime: 0x([0-9a-f]+)")
DEVICE = re.compile(r"Device major/minor number: ([0-9a-f]+):([0-9a-f]+)")
XATTR = re.compile(r"^  (\S+) \((\d+)\)")


def ext4_path(name):
    name = name.removeprefix("./").rstrip("/")
    return "/" + name if name else "/"


def debugfs_stats(image, paths):
    script = "".join(f'stat "{path}"\n' for path in paths)
    env = dict(os.environ, DEBUGFS_PAGER="__none__")
    result = subprocess.run(
        ["debugfs", "-f", "-", image], input=script, capture_output=True, text=True, env=env, check=True
    )
    stats, current = {}, None
    for line in result.stdout.splitlines():
        if line.startswith("debugfs: stat "):
            current = {"xattrs": {}}
            stats[line.removeprefix("debugfs: stat ").strip('"')] = current
            continue
        if current is None:
            continue
        if m := STAT_HEAD.match(line):
            current.update(inode=int(m[1]), type=m[2], mode=int(m[3], 8))
        elif m := OWNER.match(line):
            current.update(uid=int(m[1]), gid=int(m[2]), size=int(m[3]))
        elif m := MTIME.match(line):
            current["mtime"] = int(m[1], 16)
        elif m := DEVICE.search(line):
            current["dev"] = (int(m[1], 16), int(m[2], 16))
        elif m := XATTR.match(line):
            current["xattrs"][m[1]] = int(m[2])
    return stats

def debugfs_cat(image, path):
    env = dict(os.environ, DEBUGFS_PAGER="__none__")
    result = subprocess.run(
        ["debugfs", "-R", f'cat "{path}"', image], capture_output=True, text=True, env=env, check=True
    )
    return result.stdout


def tar_xattrs(member):
    prefix = "SCHILY.xattr."
    return {
        key.removeprefix(prefix): len(value.encode("utf-8", "surrogateescape"))
        for key, value in member.pax_headers.items()
        if key.startswith(prefix)
    }


def check(member, stat, stats):
    if member.type == tarfile.LNKTYPE:
        target = stats.get(ext4_path(member.linkname))
        if not target or target.get("inode") != stat.get("inode"):
            return "hardlink does not share the inode of " + member.linkname
        return None

    problems = []
    want_type = TYPES.get(member.type)
    if want_type is None:
        return f"unexpected tar type {member.type!r}"
    if stat.get("type") != want_type:
        problems.append(f"type {stat.get('type')} != {want_type}")
    if stat.get("mode") != member.mode & 0o7777:
        problems.append(f"mode {stat.get('mode'):o} != {member.mode & 0o7777:o}")
    if (stat.get("uid"), stat.get("gid")) != (member.uid, member.gid):
        problems.append(f"owner {stat.get('uid')}:{stat.get('gid')} != {member.uid}:{member.gid}")
    if member.type == tarfile.REGTYPE and stat.get("size") != member.size:
        problems.append(f"size {stat.get('size')} != {member.size}")
    if member.type == tarfile.SYMTYPE and stat.get("size") != len(member.linkname.encode("utf-8", "surrogateescape")):
        problems.append("symlink target length differs")
    if stat.get("mtime") != int(member.mtime):
        problems.append(f"mtime {stat.get('mtime')} != {int(member.mtime)}")
    if member.type in (tarfile.CHRTYPE, tarfile.BLKTYPE) and stat.get("dev") != (member.devmajor, member.devminor):
        problems.append(f"device {stat.get('dev')} != {(member.devmajor, member.devminor)}")
    # ext4 keeps POSIX ACLs and capabilities as xattrs too, so names must match exactly.
    if stat["xattrs"] != tar_xattrs(member):
        problems.append(f"xattrs {stat['xattrs']} != {tar_xattrs(member)}")
    return "; ".join(problems) or None


def main():
    tar_path, image = sys.argv[1:3]
    with tarfile.open(tar_path, encoding="utf-8", errors="surrogateescape") as tar:
        members = tar.getmembers()

    paths = [ext4_path(m.name) for m in members]
    stats = debugfs_stats(image, paths)

    failures = []
    for member, path in zip(members, paths):
        stat = stats.get(path)
        if not stat or "inode" not in stat:
            failures.append(f"{path}: missing from ext4")
            continue
        if problem := check(member, stat, stats):
            failures.append(f"{path}: {problem}")

    machine_id = stats.get("/etc/machine-id", {})
    if machine_id.get("type") != "regular" or machine_id.get("size") != 0:
        failures.append("/etc/machine-id: must be an empty regular file")

    hostname = stats.get("/etc/hostname", {})
    if hostname.get("type") != "regular" or debugfs_cat(image, "/etc/hostname") != "sbxr\n":
        failures.append("/etc/hostname: must be a regular file containing the dot-free name sbxr")

    for failure in failures[:50]:
        print("verify:", failure)
    if failures:
        sys.exit(f"verify: {len(failures)} of {len(members)} entries differ")

    xattr_count = sum(1 for m in members if tar_xattrs(m))
    links = sum(1 for m in members if m.type == tarfile.LNKTYPE)
    print(f"verify: {len(members)} entries match ({links} hardlinks, {xattr_count} with xattrs)")


if __name__ == "__main__":
    main()
