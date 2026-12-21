# Development

Use the [test standards](docs/testing.md) to choose the owner and decide which
coverage to retain.

Use the minimum Go toolchain in go.mod with GOWORK=off, npm with the checked-in
lockfile and the Node version in the SDK manifest's `engines.node`. `make tools`
installs the pinned linter and vulnerability scanner. Install and build from the
repository root.

```sh
npm ci
make tools
make check
make example
```

The Go race suite uses temporary SQLite files, real subprocesses and loopback
sockets. The JavaScript check typechecks the workspace, runs runtime and React
tests and installs the SDK tarball alone before testing a second installation
with the matching runtime. These checks need registry access or a populated npm cache. The example crosses Go and Node through the real local
driver, including the generic streaming and cancellation exercise. `make security`
runs the vulnerability gate.

## Generation

Run `go generate ./...` and `npm run build` after changing a wire declaration or
contract owner. CI checks drift. The generator projects Go author declarations
into `sdk/typescript/src/author.generated.ts`. The Node entry receives its
portable profile, message types, decoders and startup stages in
`sdk/typescript/src/node/profile.generated.ts`. The browser bridge receives
`runtime/typescript/src/protocol.generated.ts`. Both use the codec models in
`internal/tsmodel`. Change the Go declaration to change a field or its encoding.

The generator also projects the SDK version into the runtime manifest and CLI
and reads the module path and language version from `go.mod`. Each example owns
its projection at its command entry point, such as
`go run ./examples/cmd/document -command generate -out <path>`.

The Go compiler refuses package cycles, oxlint's `import/no-cycle` refuses
JavaScript and TypeScript module cycles, and the
[architecture test](scripts/architecture_test.go) keeps the kernel beneath its
adapters, MCP optional and examples on public packages.

## Integration paths

- `scripts/check-browser-workflows.sh` runs the browser author and document
  workflows against real local servers; `FRAME_CHROME_EXECUTABLE` adds Chromium
  crash, reconnect and development-loop scenarios.
- `make test-dev` runs `framedev` against independent browser authors and a
  standalone Node plugin with an installed SDK tarball.
- `go test -tags frame_interop -count=1 ./runtime/managed` runs the two-way
  Go/Node streaming and cancellation exercise after the SDK is built.

Application-specific protocols, such as Flame's MCP business protocol, are
qualified in their owning application.

## Independent consumers

`node scripts/go-consumer.mjs` packages committed `HEAD` into a temporary Go
module proxy and tests public APIs from independent modules: the `frame new`
project, the import-policy author, installed commands run outside the checkout,
and a dependency-graph leak check. `--managed-go` exercises the installed Runner
across Host and Runner restarts (named pipe on Windows, Unix transport elsewhere).

## Releases

Choose the coordinated version in the SDK manifest, which the Go consumer,
author projects and CLI follow. Run `go generate ./...` and `npm install` to
project it, commit, and push an annotated `v0.x.y` tag whose message holds the
upgrade notes. Once every verification job passes on the tag, CI checks that the
tag matches both package versions and publishes a GitHub Release with those notes and
both `frame-sdk-<version>.tgz` and `frame-runtime-<version>.tgz`. Protocol and contract identities are
independent of package versions.
