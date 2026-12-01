"""Bounded file-tree transfer. Invoked inside a Linux sandbox by Differently."""
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import stat
import sys
import urllib.request

STAGE = Path(__file__).parent
NOFOLLOW = os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC
MODES = (0o600, 0o644, 0o700, 0o755)
MAX_FILE = 4 << 20
MAX_TOTAL = 64 << 20
SEGMENT = re.compile(r"[A-Za-z0-9_.@+ -]{1,120}\Z")
SHA = re.compile(r"[0-9a-f]{64}\Z")


def components(path):
    parts = path.split("/")
    if len(path) > 400 or any(part in (".", "..") or not SEGMENT.fullmatch(part) for part in parts):
        raise ValueError("unsafe path")
    return parts


def open_dirs(parts, root, create=False):
    fd = os.dup(root)
    try:
        for name in parts:
            if create:
                try:
                    os.mkdir(name, 0o755, dir_fd=fd)
                except FileExistsError:
                    pass
            next_fd = os.open(name, NOFOLLOW, dir_fd=fd)
            os.close(fd)
            fd = next_fd
        result, fd = fd, None
        return result
    finally:
        if fd is not None:
            os.close(fd)


def identity(info):
    return (info.st_ino, info.st_dev, info.st_ctime_ns, info.st_mtime_ns, info.st_size, info.st_mode)


def capture(root, keep=False):
    files = []
    total = 0

    def visit(fd, prefix):
        nonlocal total
        for name in sorted(os.listdir(fd)):
            relative = prefix + name
            components(relative)
            before = os.stat(name, dir_fd=fd, follow_symlinks=False)
            if stat.S_ISDIR(before.st_mode):
                sub = os.open(name, NOFOLLOW, dir_fd=fd)
                try:
                    if identity(before) != identity(os.fstat(sub)):
                        raise ValueError("directory changed during capture")
                    visit(sub, relative + "/")
                    if identity(before) != identity(os.fstat(sub)):
                        raise ValueError("directory changed during capture")
                finally:
                    os.close(sub)
                continue
            if (not stat.S_ISREG(before.st_mode) or before.st_nlink != 1
                    or stat.S_IMODE(before.st_mode) not in MODES or before.st_size > MAX_FILE):
                raise ValueError("unsupported file type, mode, hard link or size")
            if len(files) >= 256 or total + before.st_size > MAX_TOTAL:
                raise ValueError("workspace exceeds transfer limits")
            file_fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=fd)
            with os.fdopen(file_fd, "rb") as file:
                if identity(before) != identity(os.fstat(file.fileno())):
                    raise ValueError("file changed during capture")
                data = file.read(MAX_FILE + 1)
                if identity(before) != identity(os.fstat(file.fileno())) or len(data) != before.st_size:
                    raise ValueError("file changed during capture")
            sha = hashlib.sha256(data).hexdigest()
            if keep:
                (STAGE / sha).write_bytes(data)
            files.append({"path": relative, "size": len(data), "mode": stat.S_IMODE(before.st_mode), "sha256": sha})
            total += len(data)

    visit(root, "")
    return {"version": 1, "files": sorted(files, key=lambda f: f["path"])}


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def transfer(method, grants):
    opener = urllib.request.build_opener(NoRedirect)
    for digest, grant in grants.items():
        if not SHA.fullmatch(digest):
            raise ValueError("unsafe object name")
        local = STAGE / digest
        data = local.read_bytes() if method == "PUT" else None
        request = urllib.request.Request(grant["url"], data=data, headers=grant.get("headers", {}), method=method)
        try:
            with opener.open(request, timeout=20) as response:
                if method == "GET":
                    payload = response.read(MAX_FILE + 1)
                    if len(payload) > MAX_FILE or hashlib.sha256(payload).hexdigest() != digest:
                        raise ValueError("download failed SHA-256 verification")
                    local.write_bytes(payload)
        except urllib.error.HTTPError as error:
            if method != "PUT" or error.code not in (409, 412):
                raise


def restore(parent, base, manifest):
    try:
        current = os.open(base, NOFOLLOW, dir_fd=parent)
    except FileNotFoundError:
        current = None
    if current is not None:
        try:
            if os.listdir(current):
                if capture(current) == manifest:
                    return
                raise ValueError("restore destination already contains different files")
        finally:
            os.close(current)

    staging = ".dly-restore-" + STAGE.name.removeprefix("dly-workspace-")
    try:
        os.mkdir(staging, 0o755, dir_fd=parent)
    except FileExistsError:
        # A retry after a killed helper reclaims only its own staging directory.
        shutil.rmtree(staging, dir_fd=parent)
        os.mkdir(staging, 0o755, dir_fd=parent)
    root = os.open(staging, NOFOLLOW, dir_fd=parent)
    try:
        for entry in manifest["files"]:
            *parts, name = components(entry["path"])
            digest = entry["sha256"]
            if entry["mode"] not in MODES or not SHA.fullmatch(digest):
                raise ValueError("invalid restore entry")
            data = (STAGE / digest).read_bytes()
            if len(data) != entry["size"] or hashlib.sha256(data).hexdigest() != digest:
                raise ValueError("restore failed SHA-256 verification")
            directory = open_dirs(parts, root, create=True)
            try:
                fd = os.open(name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW,
                             entry["mode"], dir_fd=directory)
                with os.fdopen(fd, "wb") as output:
                    output.write(data)
                    os.fchmod(output.fileno(), entry["mode"])
            finally:
                os.close(directory)
        if capture(root) != manifest:
            raise ValueError("restored tree verification failed")
        os.rename(staging, base, src_dir_fd=parent, dst_dir_fd=parent)
    finally:
        os.close(root)
        try:
            shutil.rmtree(staging, dir_fd=parent)
        except FileNotFoundError:
            pass


def main():
    action = sys.argv[1]
    plan = json.loads((STAGE / ("plan-" + action)).read_bytes())
    if action in ("upload", "download"):
        transfer("PUT" if action == "upload" else "GET", plan)
        return
    root = plan["directory"]
    if not root.startswith("/"):
        raise ValueError("workspace directory must be absolute")
    *parts, base = components(root[1:])
    anchor = os.open("/", NOFOLLOW)
    parent = open_dirs(parts, anchor, create=action == "restore")
    try:
        if action == "restore":
            restore(parent, base, plan["manifest"])
        elif action == "capture":
            fd = os.open(base, NOFOLLOW, dir_fd=parent)
            try:
                start = identity(os.fstat(fd))
                manifest = capture(fd, keep=True)
                if capture(fd) != manifest or identity(os.fstat(fd)) != start:
                    raise ValueError("tree changed during capture")
                print(json.dumps(manifest, separators=(",", ":")))
            finally:
                os.close(fd)
        else:
            raise ValueError("unknown transfer action")
    finally:
        os.close(parent)
        os.close(anchor)


if __name__ == "__main__":
    try:
        main()
    except Exception:
        # HTTP and filesystem exceptions can contain signed URLs and paths.
        print("workspace transfer failed", file=sys.stderr)
        sys.exit(1)
