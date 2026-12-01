#!/usr/bin/env python3
"""Test a Python wheel in an independent consumer environment."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import tomllib
import venv


CHECK_INSTALL = """
from importlib.metadata import version
from pathlib import Path
import sys

import frame_sdk

package, expected = sys.argv[1:]
installed = Path(frame_sdk.__file__).resolve()
if not installed.is_relative_to(Path(sys.prefix).resolve()):
    raise SystemExit(f"SDK was imported from outside the consumer environment: {installed}")
if frame_sdk.__version__ != expected or version(package) != expected:
    raise SystemExit(f"installed {package} version differs from the SDK manifest: expected {expected}")
print("Installed SDK:", frame_sdk.__version__, installed)
"""


def run(arguments, directory: Path, environment: dict) -> None:
    subprocess.run([str(value) for value in arguments], cwd=directory, env=environment, check=True)


def build_wheel(root: Path, directory: Path, environment: dict) -> Path:
    build = directory / "build-env"
    venv.create(build, with_pip=True, symlinks=True)
    builder = build / "bin/python"
    run([builder, "-m", "pip", "install", "setuptools==84.2.1", "wheel==0.48.0"], directory, environment)
    source = directory / "source"
    shutil.copytree(root / "python/frame", source,
                    ignore=shutil.ignore_patterns("__pycache__", "*.egg-info", "build", "dist"))
    wheels = directory / "candidate"
    run([builder, "-m", "pip", "wheel", "--no-deps", "--no-build-isolation", "--wheel-dir", wheels, source], directory, environment)
    wheel, = wheels.glob("*.whl")
    return wheel


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--wheel", type=Path, help="wheel to install instead of building a candidate")
    parser.add_argument("--benchmark", action="store_true", help="measure document queries with the installed wheel")
    parser.add_argument("--development", action="store_true", help="verify process reload with the installed wheel and Node test runner")
    args = parser.parse_args()
    if sys.version_info < (3, 12):
        raise SystemExit("Python 3.12 or newer is required")
    if os.name != "posix":
        raise SystemExit("the managed stdio SDK verification currently requires POSIX pipes")
    root = Path(__file__).resolve().parents[1]
    expected = json.loads((root / "sdk/package.json").read_text())["version"]
    package = tomllib.loads((root / "python/frame/pyproject.toml").read_text())["project"]["name"]
    environment = dict(os.environ)
    environment.pop("PYTHONPATH", None)
    environment.pop("PYTHONHOME", None)
    environment.update(PYTHONNOUSERSITE="1", PYTHONDONTWRITEBYTECODE="1", GOWORK="off")
    with tempfile.TemporaryDirectory(prefix="frame-python-consumer-") as temporary:
        directory = Path(temporary)
        if args.wheel is None:
            wheel = build_wheel(root, directory, environment)
        else:
            wheel = directory / args.wheel.name
            shutil.copyfile(args.wheel, wheel)
        consumer = directory / "consumer-env"
        venv.create(consumer, with_pip=True, symlinks=True)
        python = consumer / "bin/python"
        wheels = directory / "wheels"
        print(f"Python wheel: {wheel.name}; sha256={hashlib.sha256(wheel.read_bytes()).hexdigest()}", flush=True)
        run([python, "-m", "pip", "wheel", "--wheel-dir", wheels, wheel], directory, environment)
        run([python, "-m", "pip", "install", "--no-index", "--find-links", wheels, wheel], directory, environment)
        run([python, "-c", CHECK_INSTALL, package, expected], directory, environment)
        tests, example, corpus = directory / "tests", directory / "example", directory / "corpus"
        shutil.copytree(root / "python/frame/tests", tests, ignore=shutil.ignore_patterns("__pycache__"))
        shutil.copytree(root / "examples/authoring/python", example, ignore=shutil.ignore_patterns("__pycache__"))
        shutil.copytree(root / "value/testdata", corpus)
        environment.update(FRAME_PYTHON_EXECUTABLE=str(python), FRAME_PYTHON_EXAMPLE_DIR=str(example),
                           FRAME_PYTHON_CORPUS=str(corpus))
        run([python, "-m", "unittest", "discover", "-s", tests, "-p", "test_*.py", "-v"], directory, environment)
        run(["go", "test", "-race", "-tags", "frame_python_interop", "-count=1", "./conformance", "-run", "^TestPython"], root, environment)
        print("Installed Python wheel, shared profile corpus and real Go Host interoperability passed.", flush=True)
        if args.development:
            run(["node", "--test", "examples/authoring/development/process.test.mjs"], root, environment)
        if args.benchmark:
            run(["go", "test", "-tags", "frame_python_interop", "-run", "^$", "-bench", "^BenchmarkPythonDocumentQuery$",
                 "-benchmem", "-benchtime=250ms", "-count=7", "./conformance"], root, environment)


if __name__ == "__main__":
    main()
