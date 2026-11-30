# Authoring adoption and verification

This is the implementation map for the seven Frame/Rutis adoption work packages.
It names the public path and the original owner of each fact. Verification lives
with those owners and runs against actual callers and packaged artifacts.

## Work packages

| Package | Delivered path | Fact owner | Focused verification |
| --- | --- | --- | --- |
| W01: explain one failed plan | `host.ImportFailure` exposes the original consumer, import and candidates through Go accessors, text and JSON. | The original Host declaration resolver captures the rejected choice once. | `go test -race ./host`; `python3 scripts/go-consumer.py` |
| W02: independent author | The installed `frame new` creates the native document project. The independent Buildcheck project consumes a different native contract from the same module artifact. | Each author project owns its source. The module consumer qualifies both outside the checkout. | [Native author](../examples/authoring/native/README.md), [Buildcheck author](../examples/authoring/importpolicy/README.md), `python3 scripts/go-consumer.py` |
| W03: precise inspection | `frame inspect` and `frame verify` distinguish verified archive integrity from unassessed Host binding, profile support and execution authority. | Distribution validates content; the CLI renders that result. | `go test ./cmd/frame ./distribution` |
| W04: controlled development reload | `framedev` observes the input lock, isolates builds, updates against the expected installation and queries the replacement in a fresh Realm. | The application owns the reload. The Host names the affected instances; the Runtime and process own their exit evidence. | `make test-dev`; `python3 scripts/go-consumer.py --development` |
| W05: managed timer | The native author example runs fixed-delay polling in its original Lifetime with no overlapping callbacks. | Lifetime owns callback work and close; the timer owns only the next delay. | `go test -race ./examples/authoring/native` |
| W06: Python author | The `tangerg-frame` wheel provides exact JSON, profile-compatible schemas and duplex unary and streaming calls for a real Python document plugin. | Go owners generate semantic inputs; the session owns accepted chunks and local wire work; the launcher joins the original program. | `make test-python` |
| W07: authenticated remote capability | One `remote.Driver` binds multiple exact targets to their own mTLS endpoints. | The adapter owns authentication, the Frame peer owns the transferred channel and local handlers, and the Host owns grants and binding. | `go test -race ./remote`; `examples/authoring/remote` |

## Observed boundaries

### Planning and offline tools

`ImportFailure` keeps the consumer identity, exact slot declaration and provider
set observed by the rejected resolver operation. A later installation change
does not change that error. `errors.Is` retains the original category: automatic
Service ambiguity, invalid explicit provider sets and required absence remain
different. Collection contributions still accept their legal provider set.

An author can use those facts to supply an explicit choice, repair the required
provider, or correct a malformed selection. That advice belongs in the author
interface; the error does not select another provider or grant authority.

Archive verification executes no plugin setup, import, factory or custom Host
selection. `hostBinding: not_assessed` means no application snapshot and binding
were supplied, even when all archive bytes and declarations are intact.

[Contract comparison](../contractgen/README.md) explains old-caller shape
changes independently of exact binding. [Publisher signatures](../distribution/README.md)
attach evidence to the original archive. Installation consults current
publisher policy. [SQLite deployment](../sqlite/README.md#reopen-and-replace-a-state-directory)
describes the owner schema boundary, backup and original recovery obligations.

### Development update

The [development workflow](../examples/authoring/development/README.md) explains
the separate inputs, outputs and exit evidence. Its actual npm project installs
the SDK tarball, detects a lockfile change and processes a second save during an
original build. A changed Host installation returns the original instance IDs
it affects, including consumers on another installation. Client-only replacement
closes the original Realm with its own Runtime and child-process proofs.

The [document workbench](../examples/document/README.md#replace-the-built-in-converter)
shows how durable tasks refuse an update, how the operator finishes the original
task, and when the next update and a real conversion can succeed. A superseded
expected record tells the caller another decision intervened. Follow the
[Host's original retirement observations](../host/README.md) to distinguish a
Use, a provider's holding consumer, a pending resource and durable Use settlement.

The workbench's [publication path](../examples/document/README.md#publish-a-rendered-document)
applies the captured validators before dispatch and records the exact publisher
and original command. A receipt for the separate artifact file can complete a
task after the write's reply is lost and the Host reopens.

### Instance and resource ownership

The [Buildcheck workspace exercise](../examples/authoring/importpolicy/README.md)
borrows one analyzer from two scopes and configures another installation from
the same release. A Scope grants use of an exact binding. Installation and
Realm identity locate the implementation, with Realm affinity supplied by the
driver. Use retains the original graph for a request. Use stable business
scopes and bound request work to the original Lifetime.

For background work, the [native polling example](../examples/authoring/native/README.md)
holds the actual callback in its original Lifetime until it returns.
Cancellation requests work to stop. Close waits for that work and the resource's
own release. The [Host retirement tests](../host/diagnostics_test.go) exercise
pending resources, diagnostic failures and late proof for the same close.

### Python values, calls and lifetime

The distribution imports as `frame_sdk`. Its version comes from the SDK manifest;
portable profile, wire profile, identity limits and wire vocabulary are generated
from the existing Go owners. The installed-wheel tests reuse the shared schema
corpus, including exact numeric spelling, integer/boolean differences, Unicode,
patterns, recursive references and duplicate-value rules.

The document plugin supplies queries and a command and calls back through an
approved host import. A command retains its original business ID. The streaming
query relays document headings between the approved Go store and the original
consumer. One chunk acknowledgement controls both legs. A failed delivery
prevents a successful final result. The reader, pending requests, handlers and
accepted chunk consumers participate in the original session close.

### Authenticated connection and exit

The client captures an exact Host target and verified server name/CA. The server
requires a valid certificate chain and the allowed client's leaf certificate
digest. Capability and scope admission are checked before author preparation,
including after a slow authenticated hello. Both directions use the original
Frame wire and approved session handles on that same bounded connection.

Reconnect establishes a new session. Old exported handles and reverse imports
stay invalid; an earlier dispatched command remains outcome-unknown if its
result was lost. Local socket close and joined local protocol handlers establish
only local release. They do not assert that the independent remote program has
exited. The server's original session Lifetime joins its own handlers, while the
service can continue accepting other authenticated sessions.

## Artifact consumption and evidence

| Profile or SDK | Calls and reverse access | Resources, cancellation and exit evidence | Platform and verification entry |
| --- | --- | --- | --- |
| Native Go | Typed in-process functions, services, events and Points through exact Host imports. [Host contracts](../host/README.md) | The original Use holds implementations. Work joins the callback and the original Lifetime joins owned resources. [Native author](../examples/authoring/native/README.md) | Go toolchain from [go.mod](../go.mod). The [module consumer](../scripts/go-consumer.py) runs both independent native author projects. |
| Local process, Go and Node SDK | Portable query, command and streaming calls in both directions. [Go wire](../process/WIRE.md), [Node SDK](../sdk/src/node/README.md) | Cancellation joins original call work. The Runner proves direct child exit or, with Linux cgroup v2 enabled, exit of the original group. [Runner](../process/runner/README.md) | Managed Runner uses Unix sockets on Linux/macOS. [Go–Node conformance](../conformance/duplex_test.go), [installed SDK entries](../scripts/check-pack.mjs). |
| Local process, Windows Go stdio | Exact Go process bindings and managed stdio over a local authenticated named pipe. [Runner](../process/runner/README.md) | The original child handle proves direct-child exit. SQLite and the runner retain and reconcile the original receipt. [Process recovery](../process/recovery_test.go) | Real Windows Host invocation, cancellation, authority exclusion and restart in [Windows managed verification](https://github.com/Tangerg/frame/actions/runs/46397034411/job/141773561018). |
| Local process, Python SDK | Unary and streaming queries and commands, including approved reverse calls. [Python SDK](../python/frame/README.md) | The session joins calls, accepted chunk deliveries, owned tasks and cleanup. The original process owner joins child exit. [Python interoperability](../conformance/python_test.go) | POSIX stdio. The [Python manifest](../python/frame/pyproject.toml) owns the minimum Python version. [Installed wheel check](../scripts/check-python-sdk.py). Windows stdio is unverified. |
| Browser JavaScript and React mounts | Native calls within one Realm. Portable reverse access requires an approved import and an application-supplied transport. [Bridge](../browser/README.md), [SDK Runtime](../sdk/src/browser/README.md) | Uses own native handles, Blob URLs and mounts. Release joins local Runtime cleanup and sends its original proof for acknowledgement. [React](../sdk/src/react/README.md), [document workbench](../examples/document/README.md) | Development edits and retirement in Node and real Chromium. The live document workflow separately covers Chromium preview, release and reconnect. [Development workflows](../examples/authoring/development/README.md), [browser workflows](../scripts/check-browser-workflows.sh). |
| Authenticated remote TLS | Portable unary and streaming calls and exact approved reverse imports. Each declared target has its own explicit endpoint and credentials. [Remote adapter](../remote/README.md) | The peer joins local transport and handlers. The serving Lifetime owns its own handlers and the remote service keeps its own program exit authority. [Disconnect tests](../remote/remote_test.go) | Loopback mTLS and multi-target installation through verified archives. [Remote author workflow](../examples/authoring/remote/README.md), [archive acceptance](../remote/targets_test.go). |
| MCP tools and text resources | Approved unary tools and text queries with an exact resource URI. [MCP profiles](../process/mcp/README.md) | Stdio cancellation can leave a dispatched outcome unknown. The same managed Runner proves direct child exit. [Process adapter](../process/mcp/README.md) | Unix managed local Runner. [Adapter suite](../process/mcp), part of the Go module. |
| Wasm transform | One approved portable unary query over a guest with no host imports. [Guest ABI](../wasm/README.md) | Each call owns a fresh guest instance, with linear-memory, time and JSON size budgets. The original borrow joins execution. [Driver](../wasm/transform.go) | Archive installation, a real transform, interrupted computation and memory limits through the [Host acceptance suite](../wasm/driver_test.go). |
| Static resources | Verified archive resources read as bytes. [Distribution](../distribution/README.md) | A lease and the original Use retain immutable content during access. [Document theme test](../examples/document/app_test.go) | Go filesystem tests and the native document workbench. [Distribution suite](../distribution). |

The public [v0.6.0 release](https://github.com/Tangerg/frame/releases/tag/v0.6.0)
has separate [published-consumer evidence](https://github.com/Tangerg/frame/actions/runs/46377174530).
That run downloaded the release SDK tarball and Python wheel, verified both
archives against their checksums, and consumed the v0.6.0 Go module through
the public proxy and checksum service. Its installed `frame new` generated and
tested the independent native document project. The independent Buildcheck
exercise and packed SDK development loop in the table qualify the current
repository and its committed candidates. They need their own evidence at the
release tag that first includes them.

The [development guide](../DEVELOPMENT.md) gives the commands for a working
tree, committed candidate and exact release tag. Record the platform, artifact
and observed outcome for the command that actually ran.

The [runtime and storage baseline](performance.md) records representative
costs for the public paths and gives reproducible commands.
