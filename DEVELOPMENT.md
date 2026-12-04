# Development

Use the [test standards](docs/testing.md) to choose the owner and decide which coverage to retain.

Use the minimum Go toolchain in go.mod with GOWORK=off. `make tools` installs the pinned linter and vulnerability scanner used by CI. Use npm with the checked-in lockfile and the Node version that the SDK manifest declares in `engines.node`; npm warns when the running Node is older. Use Python 3.12+ for the Python SDK. Install and build from the repository root. The distribution store supports Unix and Windows NTFS. Separate Windows jobs exercise the managed Go stdio profile and the Chromium document workbench.

```sh
npm ci
make tools
make check
make example
```

The Go race suite uses temporary SQLite files, real subprocesses and loopback sockets. The JavaScript check typechecks the workspace, exercises runtime/React behavior and installs and tests the SDK tarball. The example crosses Go and Node through the real local driver. Run `go generate ./...` and `npm run build` after changing a wire declaration or contract owner. Generation drift is checked in CI.

The [source import graph](docs/architecture-imports.md) is checked by `make check-imports`
and `make check`. After changing internal imports, regenerate it with
`python3 scripts/check-imports.py --write` and review the changed edges.

The Go generator writes the portable and wire profiles into the Node and
Python package sources. Both SDKs can read their profiles in a clean checkout.
The generator projects the SDK manifest's release version into Python and the
CLI, and reads the Go module path and language version from `go.mod`.
`frame new` embeds its SDK-only starter and acceptance test. Each example owns its
domain projection at its command entry point. Generating
the document API uses `go run ./examples/cmd/document -command generate -out <path>`
without opening application state.

To release, verify the public commands, SDK tarball and Python wheel, then choose
a new coordinated version in the SDK manifest. Regenerate projections and update
the npm lockfile. Publish an annotated Go tag and a GitHub Release containing the
SDK tarball, Python wheel, design proposal and SHA-256 checksums. The maintainer
controls names, credentials, license and publisher policy. Protocol versions and
domain contract identities are independent of package versions. Publishing is a
separate, explicit operation; the new consumer workflow only reads artifacts.

The tarball check asks npm to resolve the artifact in a fresh consumer project.
Both the minimal browser install and the full Node/React install use that
consumer's lockfile. Resolution requires registry access or a populated npm cache.

The SDK manifest owns the coordinated release candidate version. The independent
Go consumer and generated author projects take their version from that manifest.
The private npm workspaces depend on the local SDK directory. Tag CI checks
that the Go tag matches the SDK version. Refresh the workspace lockfile with
npm after changing a manifest.

Run `make hooks` to enable local whitespace and conventional commit checks. Go formatting, vet, races, known vulnerabilities and npm lint, formatting, types, tests and packed-package consumption are checked independently in CI. `make security` runs the vulnerability gate separately with the selected Go toolchain.

`scripts/check-browser-workflows.sh` builds the Go hosts and runs the browser author and document workflows against real local servers. Set `FRAME_CHROME_EXECUTABLE` to a Chromium executable to include real browser crash and reconnect scenarios and the controlled development loop in Chromium. `go test -tags frame_interop -count=1 ./sdk/go/managed` runs the two-way streaming and cancellation exercise after the SDK has been built.

For a committed tree, `python3 scripts/go-consumer.py` creates a temporary Go
module proxy for an independent consumer. Its fixture exercises public APIs
against the packaged module. The `frame new` project calls a native word-count service through a scoped
Use. Its external module test checks the dependency graph for leaks from example
applications and database storage.

The product and example commands are installed from that module artifact with their documented
executable names. The buildcheck and document generator run outside the checkout.
The installed `frame new` creates the SDK-only native author project. The Go
import policy author project is copied from the module artifact and tested in a
second independent module. `--proxy <new-directory>` retains the qualified
candidate for local distribution after the requested checks pass.
The script always packages committed `HEAD`. `--version` labels that candidate in
the temporary proxy. Add `--development` to build the SDK and exercise the
installed `framedev` with author fixtures from the same committed source archive.

On Windows, run `python scripts/go-consumer.py --managed-go` to exercise the
installed Runner with an independent Go Host. The same command on Linux or
macOS uses the platform's Unix transport. The fixture verifies a dispatched
query's cancellation, the original child exit, and completion of the original
exit handoff after both the Host and Runner restart.

For a published release, use the exact tag's unmodified tracked sources, install
the Node workspace and build the SDK, then run:

```sh
python3 scripts/check-published.py --tag v0.x.y
```

The tag must match that checkout and the SDK manifest. The release includes
`frame-sdk-<version>.tgz`, `tangerg_frame-<version>-py3-none-any.whl` and
`SHA256SUMS`. The script verifies both downloaded archives against their recorded
digests and installs them in independent consumers. It then calls
`scripts/go-consumer.py --public`, which uses `proxy.golang.org` and
`sum.golang.org` with a fresh module cache. The installed `framedev` runs
against that same verified SDK tarball. The `Published consumers` workflow
runs this path after a release is published, or for an explicitly selected tag.

## Python and development author paths

`make test-python` builds a real wheel. `python3 scripts/check-python-sdk.py
--wheel <path>` runs the same checks against a supplied wheel. The runner gathers
dependencies into a temporary wheelhouse and installs into an independent
consumer environment. It checks the installed version against the coordinated
SDK manifest before running the shared schema corpus and Python lifecycle tests.
A real Go Host then exercises the copied Python document plugin over subprocess
pipes, with the original `exec.Cmd.Wait` owning program exit. Building the wheel
and fetching its dependencies need package-index access. Runtime tests use no
external service. `make test-python` also runs the managed reload workflow using
the installed wheel. Use `--development` on the script to run that workflow.
`make check` includes this gate.

`make test-dev` runs `framedev` against independent browser authors and a
standalone Node plugin with an installed SDK tarball. The workflows cover
source edits, build and preparation failures, a retained Use, and observation
of the original Runtime exit and durable settlement. `make example` runs
it before the process conformance checks. The development workflow needs the SDK manifest's Node version, the npm registry
for build dependencies, and loopback TCP for the original Browser Bridge.

`go test -race ./sdk/go/remote` uses real loopback TLS with test certificates. It covers
both directions of the original process wire, authenticated target admission,
stale handles, cancellation, bounded messages and original handler joining.
See [the adoption map](docs/authoring-adoption.md) for the public entry and
semantic owner of each report work package.

Application-specific process protocols are qualified in their owning application.
Flame owns its MCP business protocol and its adapter over `process.Protocol`.
Frame's generic Go/Node
streaming and cancellation exercise runs through `make example`, while the public
module consumer and packed SDK checks verify use without an application checkout.
