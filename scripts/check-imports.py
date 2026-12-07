"""Refuse import cycles across the Go, JavaScript/TypeScript and Python source graphs."""

import ast
from graphlib import CycleError, TopologicalSorter
import json
import os
from pathlib import Path
import subprocess


ROOT = Path(__file__).resolve().parents[1]
PLATFORMS = (("darwin", "arm64"), ("linux", "amd64"), ("windows", "amd64"))
JS = {".js", ".mjs", ".ts", ".tsx", ".mts"}


def source_files():
    files = set()
    for directory, children, names in Path(".").walk():
        children[:] = [
            name for name in children
            if name not in {".git", ".venv", "node_modules", "dist", "out", "coverage", "__pycache__"}
            and directory / name != Path("sdk/python/build")
        ]
        files.update(directory / name for name in names if Path(name).suffix in JS | {".py"})
    return files


def go_packages():
    graph = {}
    for system, arch in PLATFORMS:
        rows = subprocess.check_output(
            ["go", "list", "-f", '{{.Module.Path}} {{.ImportPath}} {{join .Imports " "}}', "./..."],
            env=os.environ | {"GOWORK": "off", "GOOS": system, "GOARCH": arch}, text=True,
        )
        for row in rows.splitlines():
            module, package, *imports = row.split()
            key = "." if package == module else package.removeprefix(module + "/")
            targets = graph.setdefault(key, set())
            for name in imports:
                if name == module:
                    targets.add(".")
                elif name.startswith(module + "/"):
                    targets.add(name.removeprefix(module + "/"))
    return graph


def python_modules(files):
    sdk = Path("sdk/python/src")
    graph = {}
    for file in files:
        targets = set()

        def resolve(base):
            for path in (base.parent / (base.name + ".py"), base / "__init__.py"):
                if path in files:
                    return path.as_posix()
            return None

        def location(name, level):
            if level:
                parent = file.parents[level - 1]
            elif name.split(".")[0] == "frame_sdk" or file.is_relative_to(sdk):
                parent = sdk
            else:
                parent = file.parent
            return parent.joinpath(*name.split(".")) if name else parent

        for node in ast.walk(ast.parse(file.read_bytes(), filename=str(file))):
            if isinstance(node, ast.Import):
                for alias in node.names:
                    targets.add(resolve(location(alias.name, 0)))
            elif isinstance(node, ast.ImportFrom):
                base = location(node.module or "", node.level)
                for alias in node.names:
                    targets.add(resolve(base / alias.name) or resolve(base))
        graph[file.as_posix()] = targets - {None}
    return graph


def check_cycles(graph):
    try:
        tuple(TopologicalSorter(graph).static_order())
    except CycleError as error:
        raise SystemExit("source import cycle: " + " -> ".join(error.args[1])) from error


def main():
    os.chdir(ROOT)
    files = source_files()
    js = json.loads(subprocess.check_output(
        ["node", "scripts/source-imports.mjs"],
        input=json.dumps(sorted(f.as_posix() for f in files if f.suffix in JS)), text=True,
    ))
    for graph in (go_packages(), js, python_modules({f for f in files if f.suffix == ".py"})):
        check_cycles(graph)


if __name__ == "__main__":
    main()
