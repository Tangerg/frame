# Development

Use the [test standards](docs/testing.md) to choose the owner and decide which
coverage to retain.

Use the minimum Go toolchain in go.mod with GOWORK=off, npm with the checked-in
lockfile and the Node version in the SDK manifest's `engines.node`. `make tools`
installs the pinned linter and vulnerability scanner. Install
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
profiles into the Node sources, projects the SDK manifest's version into the CLI
and reads the module path and language version from
`go.mod`. Each example owns its projection at its command entry point, such as
`go run ./examples/cmd/document -command generate -out <path>`.

The Go compiler refuses package cycles, oxlint's `import/no-cycle` refuses
JavaScript and TypeScript module cycles, and the [architecture test](scripts/architecture_test.go) enforces Go package direction.

## Integration paths

- `scripts/check-browser-workflows.sh` runs the browser author and document
  workflows against real local servers; `FRAME_CHROME_EXECUTABLE` adds Chromium
  crash, reconnect and development-loop scenarios.
- `make test-dev` runs `framedev` against independent browser authors and a
  standalone Node plugin with an installed SDK tarball.
- `go test -tags frame_interop -count=1 ./sdk/go/managed` runs the two-way
  streaming and cancellation exercise after the SDK is built.

The [conformance matrix](docs/testing.md#conformance-matrix) lists the entry and
command for each integration. Application-specific protocols, such as Flame's
MCP business protocol, are qualified in their owning application.

## Independent consumers

`node scripts/go-consumer.mjs` packages committed `HEAD` into a temporary Go
module proxy and tests public APIs from independent modules: the `frame new`
project, the import-policy author, installed commands run outside the checkout,
and a dependency-graph leak check. `--version` labels the candidate, `--proxy
<new-directory>` keeps it, `--development` adds `framedev` with author fixtures
and `--managed-go` exercises the installed Runner across Host and Runner
restarts (named pipe on Windows, Unix transport elsewhere).

## Releases

Verify the public commands and SDK tarball, then choose a coordinated version in
the SDK manifest, which the Go consumer, author projects and CLI follow. Regenerate projections, refresh the lockfile and push an annotated Go
tag; tag CI checks it matches the SDK version. The GitHub Release carries upgrade
notes, the tarball, design proposal and `SHA256SUMS`. Protocol and contract
identities are independent of package versions.

For a published release, from the tag's unmodified sources with the SDK built:

```sh
node scripts/check-published.mjs --tag v0.x.y
```

It verifies the downloaded `frame-sdk-<version>.tgz` against `SHA256SUMS`,
installs it in independent consumers and runs `scripts/go-consumer.mjs --public` against
`proxy.golang.org` and `sum.golang.org` with a fresh module cache. The
`Published consumers` workflow runs it after each release.
