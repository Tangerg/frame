# Development

Use the [test standards](docs/testing.md) to choose the owner and decide which
coverage to retain.

Use the minimum Go toolchain in go.mod with GOWORK=off, npm with the checked-in
lockfile and the Node version in the SDK manifest's `engines.node`, and Python
3.12+. `make tools` installs the pinned linter and vulnerability scanner. Install
and build from the repository root.

```sh
npm ci
make tools
make check
make example
```

The Go race suite uses temporary SQLite files, real subprocesses and loopback
sockets. The JavaScript check typechecks the workspace, runs runtime and React
tests and installs and tests the SDK tarball (which needs registry access or a
populated npm cache). The example crosses Go and Node through the real local
driver, including the generic streaming and cancellation exercise. `make hooks`
enables local whitespace and conventional commit checks; `make security` runs
the vulnerability gate.

## Generation

Run `go generate ./...` and `npm run build` after changing a wire declaration or
contract owner; CI checks drift. The generator writes the portable and wire
profiles into the Node and Python sources, projects the SDK manifest's version
into Python and the CLI and reads the module path and language version from
`go.mod`. Each example owns its projection at its command entry point, such as
`go run ./examples/cmd/document -command generate -out <path>`.

The Go compiler refuses package cycles, oxlint's `import/no-cycle` refuses
JavaScript and TypeScript module cycles, and `make check-imports` runs pylint's
`cyclic-import` check over the Python sources (`make tools` installs it); the
[architecture test](scripts/architecture_test.go) enforces Go package direction.

## Integration paths

- `scripts/check-browser-workflows.sh` runs the browser author and document
  workflows against real local servers; `FRAME_CHROME_EXECUTABLE` adds Chromium
  crash, reconnect and development-loop scenarios.
- `make test-python` builds a wheel and runs `scripts/check-python-sdk.py`
  (`--wheel <path>` for a supplied wheel): an isolated install, the shared schema
  corpus, lifecycle tests, a real Go Host driving the Python document plugin and,
  with `--development`, the managed reload workflow. Building needs package-index
  access; tests use no external service.
- `make test-dev` runs `framedev` against independent browser authors and a
  standalone Node plugin with an installed SDK tarball.
- `go test -tags frame_interop -count=1 ./sdk/go/managed` runs the two-way
  streaming and cancellation exercise after the SDK is built.

The [conformance matrix](docs/testing.md#conformance-matrix) lists the entry and
command for each integration. Application-specific protocols, such as Flame's
MCP business protocol, are qualified in their owning application.

## Independent consumers

`python3 scripts/go-consumer.py` packages committed `HEAD` into a temporary Go
module proxy and tests public APIs from independent modules: the `frame new`
project, the import-policy author, installed commands run outside the checkout,
and a dependency-graph leak check. `--version` labels the candidate, `--proxy
<new-directory>` keeps it, `--development` adds `framedev` with author fixtures
and `--managed-go` exercises the installed Runner across Host and Runner
restarts (named pipe on Windows, Unix transport elsewhere).

## Releases

Verify the public commands, SDK tarball and wheel, then choose a coordinated
version in the SDK manifest, which the Go consumer, author projects, Python and
CLI follow. Regenerate projections, refresh the lockfile and push an annotated Go
tag; tag CI checks it matches the SDK version. The GitHub Release carries upgrade
notes, the tarball, wheel, design proposal and `SHA256SUMS`. Protocol and contract
identities are independent of package versions.

For a published release, from the tag's unmodified sources with the SDK built:

```sh
python3 scripts/check-published.py --tag v0.x.y
```

It verifies the downloaded `frame-sdk-<version>.tgz` and
`tangerg_frame-<version>-py3-none-any.whl` against `SHA256SUMS`, installs them in
independent consumers and runs `scripts/go-consumer.py --public` against
`proxy.golang.org` and `sum.golang.org` with a fresh module cache. The
`Published consumers` workflow runs it after each release.
