#!/usr/bin/env python3
"""Build and test the real Python wheel in an independent consumer environment."""

import hashlib
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import venv


def run(arguments, directory: Path, environment: dict) -> None:
    subprocess.run([str(value) for value in arguments], cwd=directory, env=environment, check=True)


def main() -> None:
    if sys.version_info < (3, 12):
        raise SystemExit("Python 3.12 or newer is required")
    if os.name != "posix":
        raise SystemExit("the managed stdio SDK verification currently requires POSIX pipes")
    root = Path(__file__).resolve().parents[1]
    environment = dict(os.environ)
    environment.pop("PYTHONPATH", None)
    environment.pop("PYTHONHOME", None)
    environment.update(PYTHONNOUSERSITE="1", PYTHONDONTWRITEBYTECODE="1", GOWORK="off")
    with tempfile.TemporaryDirectory(prefix="frame-python-consumer-") as temporary:
        directory = Path(temporary)
        build, consumer = directory / "build-env", directory / "consumer-env"
        venv.create(build, with_pip=True, symlinks=True)
        venv.create(consumer, with_pip=True, symlinks=True)
        builder, python = build / "bin/python", consumer / "bin/python"
        run([builder, "-m", "pip", "install", "setuptools==84.2.1", "wheel==0.48.0"], directory, environment)
        source = directory / "source"
        shutil.copytree(root / "python/frame", source,
                        ignore=shutil.ignore_patterns("__pycache__", "*.egg-info", "build", "dist"))
        wheels = directory / "wheels"
        run([builder, "-m", "pip", "wheel", "--no-build-isolation", "--wheel-dir", wheels, source], directory, environment)
        wheel, = wheels.glob("tangerg_frame-*.whl")
        print(f"Python wheel: {wheel.name}; sha256={hashlib.sha256(wheel.read_bytes()).hexdigest()}", flush=True)
        run([python, "-m", "pip", "install", "--no-index", "--find-links", wheels, wheel], directory, environment)
        tests, example, corpus = directory / "tests", directory / "example", directory / "corpus"
        shutil.copytree(root / "python/frame/tests", tests, ignore=shutil.ignore_patterns("__pycache__"))
        shutil.copytree(root / "examples/authoring/python", example, ignore=shutil.ignore_patterns("__pycache__"))
        shutil.copytree(root / "value/testdata", corpus)
        environment.update(FRAME_PYTHON_EXECUTABLE=str(python), FRAME_PYTHON_EXAMPLE_DIR=str(example),
                           FRAME_PYTHON_CORPUS=str(corpus), FRAME_PYTHON_CHECKOUT=str(root))
        run([python, "-c", "import frame_sdk, os; from pathlib import Path; "
             "assert not Path(frame_sdk.__file__).resolve().is_relative_to(Path(os.environ['FRAME_PYTHON_CHECKOUT'])); "
             "print('Installed SDK:', frame_sdk.__version__, frame_sdk.__file__)"], directory, environment)
        run([python, "-m", "unittest", "discover", "-s", tests, "-p", "test_*.py", "-v"], directory, environment)
        run(["go", "test", "-race", "-tags", "frame_python_interop", "-count=1", "./conformance", "-run", "^TestPython"], root, environment)
        print("Installed Python wheel, shared profile corpus and real Go Host interoperability passed.", flush=True)


if __name__ == "__main__":
    main()
