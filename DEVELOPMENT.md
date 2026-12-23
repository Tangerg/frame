# Development

## Set up

You need the Go version of [go.mod](go.mod), npm, and a Node version that
`engines.node` in the [SDK manifest](sdk/typescript/package.json) allows. Run in the
root of the repository:

```sh
npm ci
make tools
```

`make tools` installs the Go linter and the vulnerability scanner. Make sets
`GOWORK=off`. For other Go commands set it yourself.

## Check a change

`make check` is the minimum for every change. It runs the Go tests with the race
detector, the linters, the TypeScript checks and the vulnerability scan, and it
installs the npm packages in empty projects.

Some changes need more:

| Command | Needed for a change of |
| --- | --- |
| `make example` | The process protocol, the Node SDK or `framedev`. |
| `./scripts/check-browser-workflows.sh` | The browser bridge, the browser runtime or a browser example. |
| `node scripts/go-consumer.mjs` | A public Go API, `frame new` or an installed command. It tests the last commit. With `--managed-go` it tests the installed `frame-runner` instead. |

Set `FRAME_CHROME_EXECUTABLE` to the path of Chromium to run the browser tests in it
too. [Tests](docs/testing.md) explains what to test and where.

## Generated files

`go generate ./...` writes all generated files. Run it after a change of a
message, of a contract or of the version. It needs the npm packages. CI fails if
its result differs from the commit.

| To change | Edit |
| --- | --- |
| The TypeScript contract types and lifetime limits | [sdk/go](sdk/go) |
| The process protocol | [internal/duplex/shapes.go](internal/duplex/shapes.go) |
| The browser protocol | [runtime/browser/protocol.go](runtime/browser/protocol.go) |
| The API of an example | The Go types of that example |

A WebAssembly test file is built from the text file next to it. Run
`wat2wasm testdata/<name>.wat -o testdata/<name>.wasm` in `runtime/wasm`.

## Packages

The SDK and the kernel in `runtime/host` import no adapter, only `runtime/mcp`
imports the MCP SDK, and examples import only public packages. The
[architecture test](scripts/architecture_test.go) checks this.

## Release

1. Set the version in `sdk/typescript/package.json`. Run `go generate ./...` and
   `npm install`, and commit the result.
2. Push an annotated tag `v0.x.y`. Its message becomes the release notes, so
   describe there what users have to change.
3. CI runs all checks and publishes a GitHub release with both npm packages.
