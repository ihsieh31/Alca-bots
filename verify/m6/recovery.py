"""Offline Alca recovery drill. Run as an unprivileged operator on private copies."""
import argparse
import contextlib
import datetime
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import sqlite3
import stat
import sys
import tempfile

DB = "db/alca.sqlite"
TREES = ("homes", "browser", "vault", "runs")
ID = re.compile(r"[0-9]{8}T[0-9]{12}Z")


def require(condition, message):
    if not condition:
        raise ValueError(message)


def digest(path):
    with path.open("rb") as src:
        return hashlib.file_digest(src, "sha256").hexdigest()


def database(path):
    require(stat.S_ISREG(path.lstat().st_mode) and path.stat().st_size >= 512,
            "missing or empty database")
    return contextlib.closing(sqlite3.connect(path.as_uri() + "?mode=ro", uri=True))


def check(path):
    with database(path) as db:
        db.execute("PRAGMA trusted_schema=OFF")
        require(db.execute("PRAGMA integrity_check").fetchall() == [("ok",)],
                "database integrity check failed")
        require(db.execute("PRAGMA foreign_key_check").fetchone() is None,
                "foreign key violation")


def snapshots(repo):
    return sorted(p for p in repo.iterdir()
                  if ID.fullmatch(p.name) and stat.S_ISDIR(p.lstat().st_mode)
                  and (p / ".alca-recovery").is_file())


def collect(root, stage, previous):
    entries = {}

    def save(name, stream, mode):
        tmp = stage / "incoming"
        with tmp.open("xb") as out:
            shutil.copyfileobj(stream, out)
        key = digest(tmp)
        blob = stage / key
        if not blob.exists():
            old = previous / key if previous else None
            if old and old.exists() and stat.S_ISREG(old.lstat().st_mode) and digest(old) == key:
                os.link(old, blob)
            else:
                tmp.rename(blob)
        tmp.unlink(missing_ok=True)
        entries[name] = [key, mode & 0o700]

    require(stat.S_ISDIR((root / "db").lstat().st_mode), "invalid db directory")
    snapshot = stage / "snapshot"
    with database(root / DB) as src, contextlib.closing(sqlite3.connect(snapshot)) as dst:
        src.backup(dst)
        dst.execute("PRAGMA journal_mode=DELETE")
    check(snapshot)
    with snapshot.open("rb") as stream:
        save(DB, stream, 0o600)
    snapshot.unlink()

    def fail(error):
        raise error

    for tree in TREES:
        base = root / tree
        try:
            mode = base.lstat().st_mode
        except FileNotFoundError:
            require(tree != "homes", "missing homes")
            continue
        require(stat.S_ISDIR(mode), "invalid source tree")
        for directory, dirs, files, fd in os.fwalk(base, onerror=fail):
            relative = Path(directory).relative_to(root)
            entries[str(relative)] = None
            for name in dirs + files:
                info = os.stat(name, dir_fd=fd, follow_symlinks=False)
                if stat.S_ISDIR(info.st_mode):
                    continue
                require(stat.S_ISREG(info.st_mode) and info.st_nlink == 1,
                        "unsupported link or special file")
                flags = os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK
                with os.fdopen(os.open(name, flags, dir_fd=fd), "rb") as stream:
                    require(os.path.samestat(info, os.fstat(stream.fileno())), "source changed")
                    save(str(relative / name), stream, info.st_mode)
                    require(info.st_ctime_ns == os.fstat(stream.fileno()).st_ctime_ns,
                            "source changed")
    return entries


def create(root, repo):
    require(not repo.is_relative_to(root) and not root.is_relative_to(repo),
            "use separate data and repository directories")
    old = snapshots(repo)
    stamp = datetime.datetime.now(datetime.timezone.utc).strftime("%Y%m%dT%H%M%S%fZ")
    require(not old or stamp > old[-1].name, "clock did not advance")
    with tempfile.TemporaryDirectory(dir=repo) as tmp:
        stage = Path(tmp)
        entries = collect(root, stage, old[-1] if old else None)
        manifest = stage / "manifest.json"
        manifest.write_text(json.dumps([stamp, entries], sort_keys=True), encoding="ascii")
        fingerprint = digest(manifest)
        (stage / ".alca-recovery").touch()
        stage.rename(repo / stamp)
    print(stamp, fingerprint, flush=True)
    for expired in old[:-6]:
        shutil.rmtree(expired)


def recover(repo, stamp, fingerprint, target):
    require(ID.fullmatch(stamp) and repo / stamp in snapshots(repo), "unknown snapshot")
    source = repo / stamp
    manifest = source / "manifest.json"
    require(stat.S_ISREG(manifest.lstat().st_mode), "invalid manifest")
    raw = manifest.read_bytes()
    require(hashlib.sha256(raw).hexdigest() == fingerprint, "manifest mismatch")
    identity, entries = json.loads(raw)
    require(identity == stamp and DB in entries and "homes" in entries, "invalid snapshot")
    if target:
        require(not target.is_relative_to(repo) and not os.path.lexists(target),
                "restore requires a new directory outside repository")
    with tempfile.TemporaryDirectory(dir=target.parent if target else None) as tmp:
        stage = Path(tmp)
        (stage / "db").mkdir()
        for name, entry in sorted(entries.items()):
            path = Path(name)
            require(path.parts and not path.is_absolute() and ".." not in path.parts
                    and (name == DB or path.parts[0] in TREES), "invalid path")
            output = stage / path
            if entry is None:
                output.mkdir()
                continue
            key, mode = entry
            require(re.fullmatch("[0-9a-f]{64}", key), "invalid digest")
            blob = source / key
            require(stat.S_ISREG(blob.lstat().st_mode), "invalid blob")
            with blob.open("rb") as src, output.open("xb") as dst:
                shutil.copyfileobj(src, dst)
            require(digest(output) == key, "file mismatch")
            output.chmod(0o600 | (mode & 0o100))
        check(stage / DB)
        if target:
            target.mkdir()
            try:
                stage.replace(target)
            except OSError:
                target.rmdir()
                raise
    print("verified", stamp)


def main():
    os.umask(0o077)
    parser = argparse.ArgumentParser()
    parser.add_argument("repo", type=Path)
    commands = parser.add_subparsers(dest="action", required=True)
    commands.add_parser("create").add_argument("data", type=Path)
    commands.add_parser("list")
    for action in ("verify", "restore"):
        command = commands.add_parser(action)
        command.add_argument("id")
        command.add_argument("sha256")
        if action == "restore":
            command.add_argument("destination", type=Path)
    args = parser.parse_args()
    repo = args.repo.resolve()
    if args.action == "create":
        repo.mkdir(mode=0o700, exist_ok=True)
    info = repo.stat()
    require(info.st_uid == os.geteuid() and not info.st_mode & 0o077, "private repository required")
    with contextlib.closing(os.fdopen(os.open(repo / ".lock", os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW,
                                             0o600), "r+")) as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        if args.action == "create":
            create(args.data.resolve(), repo)
        elif args.action == "list":
            for item in snapshots(repo):
                print(item.name)
        else:
            dest = getattr(args, "destination", None)
            recover(repo, args.id, args.sha256, dest and dest.parent.resolve() / dest.name)


if __name__ == "__main__":
    try:
        main()
    except (OSError, sqlite3.Error, ValueError) as error:
        sys.exit(str(error))
