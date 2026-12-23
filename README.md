# Frame · 帧

Frame is a plugin framework for applications that must know exactly which plugin
provides what, and when it has ended. A plugin declares its imports and exports.
The application chooses the providers and who may use them. Frame connects them and
keeps every provider alive while it is in use.

A plugin can be a Go package, a process, a remote service, an MCP server, a browser
module or a WebAssembly module.

## Try it

You need the Go version of [go.mod](go.mod). This example checks a text with four
kinds of plugins:

```sh
printf '  TODO example  \n' | go run ./examples/cmd/buildcheck
```

This one runs a plugin as a Node process, on Linux or macOS. It needs npm and a Node
version that `engines.node` in the [SDK manifest](sdk/typescript/package.json)
allows:

```sh
npm ci
npm run build
go run ./examples/document-indexer
```

Create a plugin of your own next to this checkout and test it:

```sh
frame_checkout="$(pwd)"
go run ./cmd/frame new --out ../word-count --module example.org/word-count
cd ../word-count
go mod edit -replace "github.com/Tangerg/frame=$frame_checkout"
go mod tidy
go test -race ./...
```

## Install

```sh
go get github.com/Tangerg/frame@latest
go install github.com/Tangerg/frame/cmd/frame@latest
go install github.com/Tangerg/frame/cmd/frame-runner@latest
go install github.com/Tangerg/frame/cmd/framedev@latest
```

The npm packages are files of each
[release](https://github.com/Tangerg/frame/releases/latest). A plugin needs
`frame-sdk-<version>.tgz`. A web application also needs
`frame-runtime-<version>.tgz` of the same release. Read
[Upgrades](docs/architecture.md#upgrades) before you change the version.

## Documentation

Start with the [architecture](docs/architecture.md), which explains the terms and
the packages.

| To write | Read |
| --- | --- |
| A native Go plugin | [Native example](examples/authoring/native/README.md) |
| A plugin that runs as a process | [Node guide](sdk/typescript/src/node/README.md), [example](examples/document-indexer/README.md) |
| A plugin that runs on a server | [Remote example](examples/authoring/remote/README.md) |
| A browser plugin | [TypeScript SDK](sdk/typescript/README.md), [example](examples/authoring/browser/README.md), [`framedev`](cmd/framedev/README.md) |
| A WebAssembly plugin | [WebAssembly units](runtime/wasm/README.md) |

| To add to an application | Read |
| --- | --- |
| Plugins | [Host](runtime/host/README.md), [example](examples/buildcheck/README.md) |
| Installations that survive a restart | [SQLite](runtime/sqlite/README.md) |
| Processes, remote services, MCP servers | [Managed processes](runtime/managed/README.md), [remote](runtime/remote/README.md), [MCP](runtime/mcp/README.md) |
| Browser plugins | [Bridge](runtime/browser/README.md), [browser runtime](runtime/typescript/README.md), [document workbench](examples/document/README.md) |
| Releases from other people | [Plugin releases](runtime/distribution/README.md), [`frame` command](cmd/frame/README.md) |

To work on Frame itself, read [Development](DEVELOPMENT.md). The
[original proposal](docs/Frame-Framework-Proposal-ZH.md) (in Chinese, also as
[PDF](docs/Frame-Framework-Proposal-ZH.pdf)) explains the design that Frame started
from.
