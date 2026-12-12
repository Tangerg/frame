# Frame · 帧

Frame is a general-purpose plugin framework for hosts that need exact service bindings and predictable resource lifetimes. A plugin declares its imports and exports. Its host chooses providers and grants access. Frame freezes those choices and protects each implementation while it is in use.

## Try this checkout

Use the Go toolchain specified in [go.mod](go.mod). For Node workspaces use npm and the Node version that [the SDK manifest](sdk/typescript/package.json) declares in `engines.node`. The native build/check example needs only Go.

```sh
printf '  TODO example  \n' | go run ./examples/cmd/buildcheck -apply
```

It composes compiler passes, analyzers, a formatter and decorators under one snapshot. The host decides their order. To run a real zero-export Node plugin with two host-owned imports, use Linux or macOS:

```sh
npm ci
npm run build
go run ./examples/document-indexer
```

The indexer receives a document-scoped reader and writer, starts only after activation and stops through its original instance. The example uses a real child process, local runner, SQLite evidence and a temporary working directory.

## Where to start

These guides describe the source in this checkout.

| Role | Code | Contract |
| --- | --- | --- |
| Native plugin author | [Typed importer and exports](examples/authoring/native/plugins.go) | Declare slots once, obtain the approved values during setup, bind each implementation once. |
| Host author | [Build/check engine](examples/buildcheck/engine.go) | Select from a common snapshot, capture the choices, borrow members within one protected access. |
| Process author | [Node unit](examples/document-indexer/index.mjs) and [Go host](examples/document-indexer/main.go) | Local duplex stdio supports exact session handles, cancellation and backpressured streaming. |
| Local plugin development | [Development workflow](examples/authoring/development/README.md) | Build an isolated browser candidate, commit through the original Host record and join the retired Realm. |
| Remote service integrator | [Authenticated connection](sdk/go/remote/README.md) | Configure exact targets with separate mTLS credentials and retain the original peer for each admitted session. |
| MCP host integrator | [Tools, text resources and prompts](sdk/go/mcp/README.md) | Bind approved operations through managed stdio or a configured HTTPS session. |
| Browser and React author | [Browser exercise](examples/authoring/browser) · [React adapter](sdk/typescript/src/react/README.md) | Native objects remain in their original realm and are held for the duration of their use. |
| Wasm author | [Transforms and WASI commands](sdk/go/wasm/README.md) | Expose one portable query through a bounded, isolated WebAssembly guest. |
| Distribution or operations | [Archive tools](cmd/frame/README.md) · [Archive format](sdk/go/distribution/README.md) · [Runner](internal/runner/README.md) · [SQLite](sdk/go/sqlite/README.md) | Content identity, installation authority, real process exit and business settlement have separate owners. |

`frame inspect plugin.zip --format text` explains verified archive content and the
binding and execution decisions still left to a Host; omit `--format` for JSON.

Create and run a standalone native word-count plugin against this checkout.

```sh
frame_checkout="$(pwd)"
go run ./cmd/frame new --out ../word-count --module example.org/word-count
cd ../word-count
go mod edit -replace "github.com/Tangerg/frame=$frame_checkout"
go mod tidy
go test -race ./...
```

The generated test installs the plugin in a Host and calls its typed service.
The released `frame new` pins its own SDK version, so the replacement is only
needed against a checkout.

## Install v0.19.0

Add the Go SDK to an application.

```sh
go get github.com/Tangerg/frame/sdk/go@v0.19.0
```

Install the command-line tools you use.

```sh
go install github.com/Tangerg/frame/cmd/frame@v0.19.0
go install github.com/Tangerg/frame/cmd/frame-runner@v0.19.0
go install github.com/Tangerg/frame/cmd/framedev@v0.19.0
```

Verify the SDK archive against the release's `SHA256SUMS` before installing.
[v0.19.0 release notes and downloads](https://github.com/Tangerg/frame/releases/tag/v0.19.0)

```sh
npm install ./frame-sdk-0.19.0.tgz
```

[TypeScript SDK guide](https://github.com/Tangerg/frame/blob/v0.19.0/sdk/typescript/README.md)

From v0.19.0, pass Go methods and capabilities by value. Compose a typed
method with `frame.NewCapability(reference, method.Method())`. Use
`frame.Send[value.JSON]` for wire-level chunks and `value.EncodingOf(t)` for
codec projections. Pass plain records to generated HTTP clients.
See the [upgrade notes](https://github.com/Tangerg/frame/releases/tag/v0.19.0)
for changes to grants, stream delivery and business refusals.

From v0.14.0, read each member of a TypeScript collection import as a `Provider`:
its `client` sits beside the `source` export the host approved.

From v0.13.0, use `frame.Refusal`, `frame.ConflictCode` and `frame.ErrConflict`
in place of their `call` package spellings, and upgrade Hosts and process units
together: the process wire now carries calling-owner evidence and business
refusals.

From v0.12.0, pass an intent to `Enable`, `Disable`, `Uninstall` and `Replace`,
and regenerate contracts: inline root schemas are now named after their method.

From v0.11.0, upgrade the Host and browser SDK together: the browser control
protocol changed and `connectRealm` no longer takes `intervalMilliseconds`. The
Python SDK is no longer published.

From v0.10.0, follow the release notes for the changed Go APIs and browser
protocol. The SQLite state format requires a fresh directory; follow the
[shutdown and backup requirements](sdk/go/sqlite/README.md#reopen-replace-and-back-up)
before replacing a deployment. There is no automatic data migration.

From v0.8.1, move Go imports under `github.com/Tangerg/frame/sdk/go` and follow
the [upgrade guide](docs/architecture.md#upgrades).

## Repository

The Go module holds the kernel (`sdk/go`), Host (`sdk/go/host`), values
(`sdk/go/value`), adapters (`process`, `managed`, `remote`, `mcp`, `browser`,
`wasm`), storage (`distribution`, `sqlite`) and the [commands](cmd). The npm
workspace publishes `@frame/sdk` from `sdk/typescript`. [Installable example commands](examples/cmd) are `authorhost`,
`buildcheck`, `document` and `remote-inspector`.

[Architecture](docs/architecture.md) · [Host and SDK upgrades](docs/architecture.md#upgrades) · [Original design proposal (PDF)](docs/Frame-Framework-Proposal-ZH.pdf) · [Original proposal source](docs/Frame-Framework-Proposal-ZH.md) · [Development and verification](DEVELOPMENT.md) · [Code rules](AGENTS.md)
