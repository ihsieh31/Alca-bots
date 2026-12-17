from pathlib import Path
import sqlite3
import subprocess
import sys
import tempfile
import unittest


class Recovery(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.repo = self.root / "archive"
        self.data = self.root / "source"
        self.target = self.root / "target"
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
        result = subprocess.run([sys.executable, Path(__file__).with_name("recovery.py"),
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
        self.cli("restore", *ref, self.target)
        db = sqlite3.connect(self.target / "db/alca.sqlite")
        self.addCleanup(db.close)
        self.assertEqual(db.execute("select * from records").fetchall(), [(42,)])
        self.assertEqual((self.target / "homes/a/文件").read_bytes(), b"original")
        self.assertTrue((self.target / "homes/a/empty").is_dir())
        self.assertEqual((self.target / "browser/b/profile").read_bytes(), b"profile")
        self.assertFalse((self.target / "run").exists())
        self.cli("restore", *ref, self.target, fail=True)

    def test_corruption(self):
        stamp, key = self.cli("create", self.data)
        self.cli("restore", stamp, "0" * 64, self.target, fail=True)
        blob = next(p for p in (self.repo / stamp).iterdir() if p.read_bytes() == b"original")
        blob.write_bytes(b"changed")
        self.cli("restore", stamp, key, self.target, fail=True)
        self.assertFalse(self.target.exists())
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
