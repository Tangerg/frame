"""Verify an external consumer of the committed candidate or its public release."""
from __future__ import annotations

import argparse
from collections.abc import Iterator
from contextlib import contextmanager
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
from zipfile import ZipFile


def git(root: Path, *arguments: str) -> str:
    return subprocess.check_output(["git", *arguments], cwd=root, text=True).strip()


def install_fixture(root: Path, commit: str, consumer: Path, source: str) -> None:
    data = subprocess.check_output(["git", "show", f"{commit}:scripts/testdata/{source}"], cwd=root)
    (consumer / source).write_bytes(data)


@contextmanager
def verification_workspace(destination: Path | None) -> Iterator[Path]:
    parent = destination.parent if destination else None
    if parent is not None:
        parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix="frame-go-consumer-", dir=parent) as scratch:
        workspace = Path(scratch)
        yield workspace
        if destination is not None:
            (workspace / "proxy").rename(destination)


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("--proxy", type=Path, help="new directory for the verified local module proxy")
    parser.add_argument("--version", help="Go module version to verify (defaults to the committed SDK version)")
    parser.add_argument("--public", action="store_true", help="consume the tag through proxy.golang.org with checksum verification")
    profile = parser.add_mutually_exclusive_group()
    profile.add_argument("--development", action="store_true", help="exercise the installed framedev with an independent packed SDK author project")
    profile.add_argument("--managed-go", action="store_true", help="verify managed Go stdio and original recovery using the installed frame-runner")
    parser.add_argument("--published-sdk", type=Path, help="verified release tarball for --public --development")
    args = parser.parse_args()
    root = Path(__file__).resolve().parents[1]
    commit = git(root, "rev-parse", "HEAD")
    release_version = "v" + json.loads(git(root, "show", commit + ":sdk/typescript/package.json"))["version"]
    version = args.version if args.version is not None else release_version
    if not re.fullmatch(r"v0\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)", version):
        parser.error("expected a v0 semantic version")
    if args.public and (args.proxy or version != release_version):
        parser.error("public consumption requires the checked-out release version and no local proxy")
    if args.public and git(root, "rev-parse", "refs/tags/" + version + "^{commit}") != commit:
        parser.error("public consumption requires HEAD at the exact published tag")
    if (args.published_sdk is not None) != (args.public and args.development):
        parser.error("--published-sdk is required exactly for --public --development")
    destination = args.proxy.absolute() if args.proxy else None
    if destination is not None and destination.exists():
        parser.error("--proxy requires a new directory for the verified candidate")
    manifest = git(root, "show", commit + ":go.mod") + "\n"
    module = re.search(r"^module ([^\s]+)$", manifest, re.M).group(1)
    toolchain = re.search(r"^go ([\d.]+)$", manifest, re.M).group(1)
    escaped = re.sub(r"[A-Z]", lambda match: "!" + match[0].lower(), module)
    archive_prefix = f"{module}@{version}/"

    with verification_workspace(destination) as temp:
        proxy = temp / "proxy"
        module_archive = temp / "source.zip"
        if not args.public:
            versions = proxy / escaped / "@v"
            versions.mkdir(parents=True, exist_ok=True)
            prefix = versions / version
            Path(str(prefix) + ".mod").write_text(manifest)
            Path(str(prefix) + ".info").write_text(json.dumps({
                "Version": version,
                "Time": git(root, "show", "-s", "--format=%cI", commit),
            }))
            (versions / "list").write_text(version + "\n")
            module_archive = Path(str(prefix) + ".zip")
        if not args.public or args.development:
            subprocess.run(["git", "archive", "--format=zip", "--prefix=" + archive_prefix,
                            "--output=" + str(module_archive), commit], cwd=root, check=True)

        consumer = temp / "consumer"
        consumer.mkdir()
        dependency = f"go {toolchain}\n\nrequire {module} {version}\n"
        (consumer / "go.mod").write_text("module example.org/editor\n\n" + dependency)
        cached_proxy = os.environ.get("GOPROXY", "https://proxy.golang.org")
        env = dict(os.environ, GOWORK="off", GONOPROXY="none", GONOSUMDB=module, GOMODCACHE=str(temp / "modules"),
                   GOPROXY=proxy.as_uri() + "," + cached_proxy)
        if args.public:
            env.update(GOENV="off", GOFLAGS="", GOPROXY="https://proxy.golang.org", GONOSUMDB="none",
                       GOPRIVATE="none", GOSUMDB="sum.golang.org")
        binaries = temp / "bin"
        command_env = dict(env, GOBIN=str(binaries))
        names = ("frame-runner",) if args.managed_go else ("frame", "frame-runner", "frame-migrate", "framedev", "authorhost", "buildcheck", "document", "remote-inspector")
        suffix = subprocess.check_output(["go", "env", "GOEXE"], cwd=consumer, env=env, text=True).strip()
        commands = {name: binaries / (name + suffix) for name in names}
        packages = ("cmd/frame-runner",) if args.managed_go else ("cmd/...", "examples/cmd/...")
        subprocess.run(["go", "install", *(f"{module}/{package}@{version}" for package in packages)],
                       cwd=consumer, env=command_env, check=True)
        for name, path in commands.items():
            if not path.is_file() or not os.access(path, os.X_OK):
                raise RuntimeError(f"installed command is missing or is not executable: {name}")
        origin = "public proxy" if args.public else f"committed candidate {commit[:12]}"
        if args.managed_go:
            install_fixture(root, commit, consumer, "managed_go_test.go")
            worker_source = "managed_worker_test.go"
            install_fixture(root, commit, consumer, worker_source)
            worker = binaries / ("editor-worker" + suffix)
            dependencies = subprocess.check_output(
                ["go", "list", "-mod=mod", "-test", "-deps", worker_source], cwd=consumer, env=env, text=True,
            ).splitlines()
            if "modernc.org/sqlite" in dependencies or module + "/internal/runner" in dependencies:
                raise RuntimeError("the standalone plugin SDK pulled in host execution or storage")
            subprocess.run(["go", "test", "-mod=mod", "-c", "-o", str(worker), worker_source],
                           cwd=consumer, env=env, check=True)
            fixture_env = dict(env, FRAME_INSTALLED_RUNNER=str(commands["frame-runner"]),
                               FRAME_INSTALLED_GO_WORKER=str(worker))
            subprocess.run(["go", "test", "-mod=mod", "-count=1", "-v", "-run", "^TestInstalledManagedGo$", "."],
                           cwd=consumer, env=fixture_env, check=True)
            print(f"Verified {module}@{version} from {origin} with installed managed Go execution and original recovery.")
            return

        install_fixture(root, commit, consumer, "consumer_test.go")
        subprocess.run(["go", "test", "-mod=mod", "-count=1", "./..."], cwd=consumer, env=env, check=True)
        rendered = subprocess.check_output([str(commands["buildcheck"]), "-apply"], input="  TODO artifact  \n",
                                           text=True, cwd=consumer, env=command_env)
        json.loads(rendered)
        state = temp / "unopened-state"
        projection = temp / "api.ts"
        subprocess.run([str(commands["document"]), "-command", "generate", "-out", str(projection),
                        "-state", str(state)], cwd=consumer, env=command_env, check=True)
        if state.exists() or not projection.is_file():
            raise RuntimeError("published document generator opened application state")
        scaffold = temp / "authored-project"
        subprocess.run([str(commands["frame"]), "new", "--out", str(scaffold), "--module", "example.org/authored",
                        "--version", version], cwd=consumer, env=command_env, check=True)
        dependencies = subprocess.check_output(
            ["go", "list", "-deps", "-test", "-mod=mod", "."], cwd=scaffold, env=env, text=True,
        ).splitlines()
        if "modernc.org/sqlite" in dependencies or any(name.startswith(module + "/examples/") for name in dependencies):
            raise RuntimeError("the generated native project depends on a sample application or its storage")
        subprocess.run(["go", "test", "-mod=mod", "-count=1", "./..."], cwd=scaffold, env=env, check=True)
        module_source = Path(subprocess.check_output(["go", "list", "-m", "-f", "{{.Dir}}", module],
                                                   cwd=consumer, env=env, text=True).strip())
        policy = temp / "import-policy"
        policy.mkdir()
        (policy / "go.mod").write_text("module example.org/importpolicy\n\n" + dependency)
        for source in (module_source / "examples/authoring/importpolicy").glob("*.go"):
            shutil.copyfile(source, policy / source.name)
        subprocess.run(["go", "test", "-mod=mod", "-count=1", "-v", "."], cwd=policy, env=env, check=True)
        if args.development:
            with ZipFile(module_archive) as snapshot:
                snapshot.extractall(temp / "development")
            source = temp / "development" / archive_prefix
            development = dict(env, FRAME_DEV_BINARY=str(commands["framedev"]))
            if args.published_sdk is None:
                development.pop("FRAME_DEV_SDK_ARCHIVE", None)
                subprocess.run(["npm", "ci"], cwd=source, env=development, check=True)
                subprocess.run(["npm", "run", "build"], cwd=source, env=development, check=True)
            else:
                development["FRAME_DEV_SDK_ARCHIVE"] = str(args.published_sdk.resolve())
            workflow = source / "examples/authoring/development"
            subprocess.run(["node", "--test", str(workflow / "workflow.test.mjs"), str(workflow / "process.test.mjs")],
                           cwd=consumer, env=development, check=True)
        print(f"Verified {module}@{version} from {origin} with an external host, installed commands and both native author projects.")


if __name__ == "__main__":
    main()
