from pathlib import Path
import sqlite3
import subprocess
import hashlib
import json
import tempfile
import unittest


class Recovery(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        build = tempfile.TemporaryDirectory()
        cls.addClassCleanup(build.cleanup)
        cls.binary = Path(build.name) / "alca-recovery"
        subprocess.run(["go", "build", "-o", cls.binary, "./cmd/alca-recovery"],
                       cwd=Path(__file__).resolve().parents[2] / "server", check=True)

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        self.repo = self.root / "archive"
        self.data = self.root / "source"
        self.repo.mkdir(mode=0o700)
        for name in ["homes/a/empty", "browser/b", "db", "vault", "run"]:
            (self.data / name).mkdir(parents=True)
        self.file = self.data / "homes/a/文件"
        self.file.write_bytes(b"original")
        (self.data / "browser/b/profile").write_bytes(b"profile")
        (self.data / "run/transient").touch()
        self.db = sqlite3.connect(self.data / "db/alca.sqlite")
        self.addCleanup(self.db.close)
        self.db.execute("pragma journal_mode=wal")
        self.db.execute("create table records(value)")
        self.db.execute("insert into records values (42)")
        self.db.commit()

    def cli(self, *args, fail=False):
        result = subprocess.run([self.binary,
                                 self.repo, *args], capture_output=True, text=True)
        self.assertEqual(result.returncode, int(fail), result.stderr)
        if fail:
            self.assertNotIn("Traceback", result.stderr)
        return result.stdout.split()

    def test_wal_and_portable_restore(self):
        ref = self.cli("create", self.data)
        self.file.unlink()
        self.db.execute("delete from records")
        self.db.commit()
        self.repo = self.repo.rename(self.root / "moved")
        self.cli("verify", *ref)
        self.target = self.repo / ("restored-" + ref[0])
        self.cli("restore", *ref)
        db = sqlite3.connect(self.target / "db/alca.sqlite")
        self.addCleanup(db.close)
        self.assertEqual(db.execute("select * from records").fetchall(), [(42,)])
        self.assertEqual((self.target / "homes/a/文件").read_bytes(), b"original")
        self.assertTrue((self.target / "homes/a/empty").is_dir())
        self.assertEqual((self.target / "browser/b/profile").read_bytes(), b"profile")
        self.assertFalse((self.target / "run").exists())
        self.cli("restore", *ref, fail=True)

    def test_corruption(self):
        stamp, key = self.cli("create", self.data)
        self.cli("restore", stamp, "0" * 64, fail=True)
        blob = next(p for p in (self.repo / stamp).iterdir() if p.read_bytes() == b"original")
        blob.write_bytes(b"changed")
        self.cli("restore", stamp, key, fail=True)
        self.assertFalse((self.repo / ("restored-" + stamp)).exists())
        self.cli("verify", *self.cli("create", self.data))

    def test_retention_and_reuse(self):
        ids = [self.cli("create", self.data)[0] for _ in range(8)]
        self.assertEqual(self.cli("list"), ids[1:])
        self.assertFalse((self.repo / ids[0]).exists())
        blob = next(p for p in (self.repo / ids[-1]).iterdir() if p.read_bytes() == b"original")
        self.assertEqual(blob.stat().st_nlink, 7)

    def test_links_and_failed_creation(self):
        self.file.unlink()
        self.file.symlink_to(self.data / "db/alca.sqlite")
        self.cli("create", self.data, fail=True)
        self.assertEqual(self.cli("list"), [])

    def test_invalid_foreign_key(self):
        self.db.executescript("create table parent(id primary key);"
                              "create table child(id references parent);"
                              "insert into child values (1);")
        self.cli("create", self.data, fail=True)
        self.assertEqual(self.cli("list"), [])

    def test_private_repo_and_staging(self):
        self.repo.chmod(0o755)
        self.cli("create", self.data, fail=True)
        self.repo.chmod(0o700)
        self.cli("create", self.repo, fail=True)
        stamp, key = self.cli("create", self.data)
        target = self.repo / ("restored-" + stamp)
        target.mkdir()
        self.cli("restore", stamp, key, fail=True)
        self.assertEqual(list(target.iterdir()), [])
        self.assertFalse(list(self.repo.glob(".verify-*")))

    def test_manifest_bounds_and_legacy_encoding(self):
        stamp, key = self.cli("create", self.data)
        path = self.repo / stamp / "manifest.json"
        identity, entries = json.loads(path.read_bytes())
        self.assertEqual(identity, stamp)
        def rewrite(raw):
            path.write_bytes(raw)
            return hashlib.sha256(raw).hexdigest()
        legacy = json.dumps([stamp, entries], sort_keys=True).encode("ascii")
        self.cli("verify", stamp, rewrite(legacy))
        duplicate = legacy.replace(b'"homes": null', b'"homes": null, "homes": null')
        self.cli("verify", stamp, rewrite(duplicate), fail=True)
        for name in ("../escape", "/absolute", "homes/../escape", "run/socket"):
            modified = dict(entries)
            modified[name] = entries["homes/a/文件"]
            receipt = rewrite(json.dumps([stamp, modified]).encode())
            self.cli("restore", stamp, receipt, fail=True)
        self.assertFalse((self.repo / "escape").exists())
        self.assertFalse(list(self.repo.glob("restored-*")))

    def test_blob_symlink_and_invalid_db(self):
        stamp, key = self.cli("create", self.data)
        path = self.repo / stamp / "manifest.json"
        _, entries = json.loads(path.read_bytes())
        db = self.repo / stamp / entries["db/alca.sqlite"][0]
        moved = db.rename(self.root / "external")
        db.symlink_to(moved)
        self.cli("verify", stamp, key, fail=True)
        bad = b"X" * 1024
        digest = hashlib.sha256(bad).hexdigest()
        (self.repo / stamp / digest).write_bytes(bad)
        entries["db/alca.sqlite"][0] = digest
        raw = json.dumps([stamp, entries]).encode()
        path.write_bytes(raw)
        self.cli("restore", stamp, hashlib.sha256(raw).hexdigest(), fail=True)
        self.assertFalse(list(self.repo.glob("restored-*")))
