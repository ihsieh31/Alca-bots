import os
from pathlib import Path
import plistlib
import subprocess
import sys
from tempfile import TemporaryDirectory
import unittest


class PrepareM1Test(unittest.TestCase):
    def test_staging_escapes_paths_and_never_overwrites(self):
        script = Path(__file__).with_name("prepare-m1.py")
        with TemporaryDirectory() as parent:
            output = Path(parent) / "rendered"
            argv = [
                sys.executable, str(script), "--output", str(output),
                "--origin", "https://alca.example.ts.net", "--service-uid", "401",
                "--admin-gid", "80", "--data-dir", '/Users/Shared/Alca & "team"',
                "--claude-bin", "/usr/local/bin/claude",
            ]
            subprocess.run(argv, check=True)
            plist_path = output / "dev.alca.alcad.plist"
            plist = plistlib.loads(plist_path.read_bytes())
            self.assertEqual(plist["UserName"], "_alca")
            self.assertEqual(plist["ProgramArguments"][0], "/Library/Application Support/Alca/bin/alcad")
            self.assertEqual(plist["StandardOutPath"], '/Users/Shared/Alca & "team"/logs/alcad.log')
            config = output / "alca.toml"
            self.assertIn('listen = "127.0.0.1:7800"', config.read_text())
            self.assertEqual(os.stat(output).st_mode & 0o777, 0o700)
            self.assertTrue(all(p.stat().st_mode & 0o777 == 0o600 for p in output.iterdir()))
            contents = config.read_bytes()
            self.assertNotEqual(subprocess.run(argv, capture_output=True).returncode, 0)
            self.assertEqual(config.read_bytes(), contents)

    def test_rejects_insecure_origin_without_output(self):
        with TemporaryDirectory() as parent:
            output = Path(parent) / "rendered"
            test = subprocess.run(
                [sys.executable, str(Path(__file__).with_name("prepare-m1.py")),
                 "--output", str(output), "--origin", "http://alca.example.ts.net",
                 "--service-uid", "401", "--admin-gid", "80",
                 "--data-dir", "/Users/Shared/Alca", "--claude-bin", "/usr/local/bin/claude"],
                capture_output=True,
            )
            self.assertNotEqual(test.returncode, 0)
            self.assertFalse(output.exists())


if __name__ == "__main__":
    unittest.main()
