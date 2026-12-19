import io
from pathlib import Path
import tempfile
import unittest
from unittest import mock

import manual_quality as launcher


@mock.patch("sys.stdout", new_callable=io.StringIO)
class ManualTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        patch = mock.patch.object(launcher, "ROOT", self.root)
        patch.start()
        self.addCleanup(patch.stop)
        patch = mock.patch.object(launcher.subprocess, "run")
        self.spawn = patch.start()
        self.addCleanup(patch.stop)
        self.spawn.return_value.returncode = 0
        self.spawn.return_value.stdout = b"[]"

    def test_no_implicit_probe(self, _):
        for args in ([], ["--help"], ["bad"], ["test", "test"], ["report"]):
            launcher.main(args)
        for choice in ("", "x", "2"):
            with mock.patch("builtins.input", return_value=choice):
                launcher.main(["menu"])
        self.spawn.assert_not_called()
        (self.root / "quality.db").touch()
        launcher.main(["report"])
        self.assertEqual(self.spawn.call_args.args[0][-2:], ["-quality-report", "2160h"])

    def test_explicit_once_no_retry(self, _):
        for args in (["menu"], ["test"]):
            self.spawn.reset_mock()
            self.spawn.return_value.returncode = 1
            with mock.patch("builtins.input", side_effect=["1", ""]):
                self.assertEqual(launcher.main(args), 1)
            self.spawn.assert_called_once()
            self.assertEqual(self.spawn.call_args.args[0][-2:], ["-quality", str(self.root / "paths.json")])
