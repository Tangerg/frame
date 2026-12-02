"""Check when the independent Go qualification publishes its local proxy."""

from pathlib import Path
import runpy
import subprocess
import sys
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch


class CandidateProxyTest(unittest.TestCase):
    def test_failed_verification_leaves_destination_unpublished(self):
        script = Path(__file__).with_name("go-consumer.py").resolve()
        real_run = subprocess.run

        def refuse_install(arguments, *args, **kwargs):
            if arguments == ["go", "env", "GOEXE"]:
                return subprocess.CompletedProcess(arguments, 0, stdout="\n")
            if arguments[:2] == ["go", "install"]:
                raise subprocess.CalledProcessError(1, arguments)
            return real_run(arguments, *args, **kwargs)

        with TemporaryDirectory() as directory:
            destination = Path(directory) / "verified-proxy"
            args = [str(script), "--proxy", str(destination), "--managed-go"]
            with patch.object(sys, "argv", args), patch.object(subprocess, "run", side_effect=refuse_install):
                with self.assertRaises(subprocess.CalledProcessError) as failed:
                    runpy.run_path(str(script), run_name="__main__")
            self.assertEqual(failed.exception.cmd[:2], ["go", "install"])
            self.assertFalse(destination.exists())


if __name__ == "__main__":
    unittest.main()
