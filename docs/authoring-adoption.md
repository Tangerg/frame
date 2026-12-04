# Authoring adoption and verification

This maps the Frame/Rutis adoption work packages and the later evolution report
to their public paths and original owners. The validation commands run against
actual callers and packaged artifacts.

## Work packages

| Package | Delivered path | Fact owner | Focused verification |
| --- | --- | --- | --- |
| W01: explain one failed plan | `host.ImportFailure` exposes the original consumer, import and candidates through Go accessors, text and JSON. | The original Host declaration resolver captures the rejected choice once. | `go test -race ./sdk/go/host`; `python3 scripts/go-consumer.py` |
| W02: independent author | The installed `frame new` creates the SDK-only word-count project. The independent Buildcheck project consumes a different native contract from the same module artifact. | Each author project owns its source. The module consumer qualifies both outside the checkout. | [Native author](../examples/authoring/native/README.md), [Buildcheck author](../examples/authoring/importpolicy/README.md), `python3 scripts/go-consumer.py` |
| W03: precise inspection | `frame inspect` and `frame verify` distinguish verified archive integrity from unassessed Host binding, profile support and execution authority. | Distribution validates content; the CLI renders that result. | `go test ./cmd/frame ./sdk/go/distribution` |
| W04: controlled development reload | `framedev` observes the input lock, isolates builds, updates against the expected installation and queries the replacement in a fresh Realm. | The application owns the reload. The Host names the affected instances; the Runtime and process own their exit evidence. | `make test-dev`; `python3 scripts/go-consumer.py --development` |
| W05: managed timer | The native author example runs fixed-delay polling in its original Lifetime with no overlapping callbacks. | Lifetime owns callback work and close; the timer owns only the next delay. | `go test -race ./examples/authoring/native` |
| W06: Python author | The `tangerg-frame` wheel provides exact JSON, profile-compatible schemas and duplex unary and streaming calls for a real Python document plugin. | Go owners generate semantic inputs; the session owns accepted chunks and local wire work; the launcher joins the original program. | `make test-python` |
| W07: authenticated remote capability | One `remote.Driver` binds multiple exact targets to their own mTLS endpoints. | The adapter owns authentication, the Frame peer owns the transferred channel and local handlers, and the Host owns grants and binding. | `go test -race ./sdk/go/remote`; `examples/authoring/remote` |

## Evolution report acceptance

The IDs match the November 30, 2026 evolution report. Each entry points to its
implementation or verification. Run records are listed in
[Artifact consumption and evidence](#artifact-consumption-and-evidence).

| Item | Delivered scope | Evidence or verification |
| --- | --- | --- |
| F-01 · Release consumption | The release guides are pinned to the documented tag. The SDK manifest drives the coordinated version and exact public consumption checks cover the Go module, SDK archive and Python wheel. | [Install guide](../README.md#install-v060), [release verifier](../scripts/check-published.py), [committed consumer](../scripts/go-consumer.py) |
| F-02 · Capability evidence | The profile table records calls, reverse access, cleanup, platform support and packaged-consumer evidence. | [Artifact consumption and evidence](#artifact-consumption-and-evidence) |
| F-03 · Second author domain | The same installed `framedev` runs independent document and PNG metadata projects. Each supplies exact contracts and a real readiness query. Buildcheck exercises a separate native Go domain. | [PNG author](../examples/authoring/image/README.md), [development workflow](../examples/authoring/development/workflow.test.mjs), [committed consumer](../scripts/go-consumer.py) |
| F-04 · Build provenance | The development operation records input and output digests and the observed startup toolchain. Author projects declare additional watched build inputs in their npm manifests, including linked workspaces. A standalone project watches its own lockfile even when the tool starts elsewhere. | [Development guide](../examples/authoring/development/README.md), [independent workflow](../examples/authoring/development/workflow.test.mjs) |
| F-05 · Development profiles | Browser authors edit, replace and query in Chromium and a Node-hosted Realm. Independent Node and Python process authors reload the entry script through the managed Runner, join the original child and query the replacement. Native Go authors rebuild and restart. | [Browser workflow](../examples/authoring/development/workflow.test.mjs), [process workflow](../examples/authoring/development/process.test.mjs) |
| F-06 · Update and exit diagnostics | The development tool and document workbench show original Use and consumer holds. They distinguish physical release, a settlement error in the Host and any proof recorded in SQLite. The workbench identifies blocked and settled tasks by their original IDs. | [Workbench update guide](../examples/document/README.md#replace-the-built-in-converter), [status acceptance](../examples/document/converter_update_test.go) |
| F-07 · Production update | One workbench update ID retains its original expected record across a task refusal. After continuation it joins the affected original instances and runs a real readiness conversion against the new exact binding. Rollback uses a fresh update decision. | [Workbench update guide](../examples/document/README.md#replace-the-built-in-converter), [Chromium workflow](../examples/document/web/browser.test.mjs) |
| F-08 · Sharing and isolation | Buildcheck exercises a shared instance and independent installation identities. Start claims retain their original scope and share retirement only within that grant. | [Author isolation acceptance](../examples/authoring/importpolicy/policy_test.go), [Host lifecycle](../sdk/go/host/README.md) |
| F-09 · Resource ownership | The native polling author uses the existing Lifetime and joins its original work. A reusable helper depends on repeated author implementations. | [Polling acceptance](../examples/authoring/native/polling_test.go), [Use retirement acceptance](../sdk/go/host/use_lifetime_test.go) |
| F-10 · Contract evolution | Offline diff reports directional changes and preserves exact binding identity. An old-contract adapter requires an actual retained consumer. | [Contract comparison](../sdk/go/contractgen/README.md), [comparison implementation](../sdk/go/contractgen/compare.go) |
| F-11 · External result confirmation | A workbench publication recovers its original result from the original publisher receipt, keeping the original command identity and retaining its binding while unsettled. | [Lost reply and reopen acceptance](../examples/document/publication_test.go) |
| F-12 · Storage upgrades | SQLite documents exclusive original-authority reopen, evidence retention, and replacement of an unsupported state directory. | [SQLite deployment](../sdk/go/sqlite/README.md#reopen-and-replace-a-state-directory) |
| F-13 · Multiple exact remote targets | Each configured installation, release and unit has its own mTLS endpoint and captured credentials. | [Target and rotation acceptance](../sdk/go/remote/targets_test.go) |
| F-14 · Remote archives | The standard distribution path installs a portable declaration-only remote unit. The application supplies its endpoint and credentials. | [Remote archive acceptance](../sdk/go/remote/targets_test.go) |
| F-15 · Remote recovery | The text inspector retries a TCP failure once before admission. The original peer retains old handles and command outcomes. Credential replacement applies at fresh preparation. | [Retry policy](../examples/authoring/remote/client_test.go), [real TLS and disconnect tests](../sdk/go/remote/remote_test.go) |
| F-16 · Python streams | The installed wheel serves duplex unary and acknowledged streams through real Go child pipes on POSIX. | [Wheel check](../scripts/check-python-sdk.py), [Python interoperability](../sdk/go/managed/python_interop_test.go) |
| F-17 · MCP scope | Approved tools, text resources and prompts work over managed stdio and Streamable HTTPS. Network units resolve exact application-approved endpoints. | [MCP profiles](../sdk/go/mcp/README.md), [real HTTPS acceptance](../sdk/go/mcp/http_test.go) |
| F-18 · Windows execution and workbench | Windows has managed Go stdio over a named pipe and an NTFS archive authority. The document workbench installs its preview bundle, recovers an original browser Realm and downloads its published result. | [Installed managed fixture](../scripts/testdata/managed_go_test.go), [Windows verification jobs](../.github/workflows/check.yml) |
| F-19 · Descendant exit | Linux cgroup v2 and Windows Job Objects retain each original execution until the kernel confirms its group is empty. Other profiles prove their direct child's exit. | [Original group acceptance](../internal/runner/containment_test.go), [Runner guide](../internal/runner/README.md) |
| F-20 · Untrusted execution | One portable query runs in a fresh Wasm transform or WASI command guest. WASI receives bounded JSON stdio and no host files, sockets or environment. The interpreter enforces time, linear-memory and function table budgets. | [Guest profiles](../sdk/go/wasm/README.md), [WASI archive acceptance](../sdk/go/wasm/wasi_test.go) |
| F-21 · Publisher trust | The original archive attestation is checked against current publisher policy, including cached releases. | [Distribution trust policy](../sdk/go/distribution/README.md#sources-and-validation), [signature implementation](../sdk/go/distribution/signature.go) |
| F-22 · Large artifacts | The document owner publishes and serves verified HTML through an authenticated attachment. The original task's JSON result carries a receipt and download reference. | [Publication acceptance](../examples/document/publication_test.go), [Chromium download](../examples/document/web/browser.test.mjs) |
| F-23 · Ordered validators | The document Host orders contributed validators for the publication stage and retires withdrawn contributors through its original bindings. | [Ordered publication acceptance](../examples/document/publication_test.go) |
| F-24 · Runtime baseline | The documented workloads measure representative Host, cross-runtime, streaming, update, storage and publication paths. Host reuse was changed after measurement. | [Measured baselines and commands](performance.md) |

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

[Contract comparison](../sdk/go/contractgen/README.md) explains old-caller shape
changes independently of exact binding. [Publisher signatures](../sdk/go/distribution/README.md)
attach evidence to the original archive. Installation consults current
publisher policy. [SQLite deployment](../sdk/go/sqlite/README.md#reopen-and-replace-a-state-directory)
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
task, and how the same update can resume and prove the replacement. A superseded
expected record tells the caller another decision intervened. Follow the
[Host's original retirement observations](../sdk/go/host/README.md) to distinguish a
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
own release. The [Host retirement tests](../sdk/go/host/diagnostics_test.go) exercise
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
| Native Go | Typed in-process functions, services, events and Points through exact Host imports. [Host contracts](../sdk/go/host/README.md) | The original Use holds implementations. Work joins the callback and the original Lifetime joins owned resources. [Native author](../examples/authoring/native/README.md) | Go toolchain from [go.mod](../go.mod). The [module consumer](../scripts/go-consumer.py) runs both independent native author projects. |
| Local process, Go and Node SDK | Portable query, command and streaming calls in both directions. [Go wire](../sdk/go/process/WIRE.md), [Node SDK](../sdk/typescript/src/node/README.md) | Cancellation joins original call work. The Runner proves direct child exit or, with Linux cgroup v2 enabled, exit of the original group. [Runner](../internal/runner/README.md) | Managed Runner uses Unix sockets on Linux/macOS. [Go–Node conformance](../sdk/go/managed/node_interop_test.go), [installed SDK entries](../scripts/check-pack.mjs). |
| Local process, Windows Go stdio | Exact Go process bindings and managed stdio over a local authenticated named pipe. [Runner](../internal/runner/README.md) | The original child handle proves direct-child exit. SQLite and the runner retain and reconcile the original receipt. [Process recovery](../sdk/go/managed/recovery_test.go) | Installed Runner and independent Host, invocation, cancellation, authority exclusion and original exit handoff after restart in [Windows managed verification](https://github.com/Tangerg/frame/actions/runs/46403372245/job/141795292528). |
| Local process, Python SDK | Unary and streaming queries and commands, including approved reverse calls. [Python SDK](../sdk/python/README.md) | The session joins calls, accepted chunk deliveries, owned tasks and cleanup. The original process owner joins child exit. [Python interoperability](../sdk/go/managed/python_interop_test.go) | POSIX stdio. The [Python manifest](../sdk/python/pyproject.toml) owns the minimum Python version. [Installed wheel check](../scripts/check-python-sdk.py). Windows stdio is unverified. |
| Browser JavaScript and React mounts | Native calls within one Realm. Portable reverse access requires an approved import and an application-supplied transport. [Bridge](../sdk/go/browser/README.md), [SDK Runtime](../sdk/typescript/src/browser/README.md) | Uses own native handles, Blob URLs and mounts. Release joins local Runtime cleanup and sends its original proof for acknowledgement. [React](../sdk/typescript/src/react/README.md), [document workbench](../examples/document/README.md) | Development edits and retirement in Node and real Chromium. The live document workflow separately covers Chromium preview, release and reconnect. [Development workflows](../examples/authoring/development/README.md), [browser workflows](../scripts/check-browser-workflows.sh). |
| Authenticated remote TLS | Portable unary and streaming calls and exact approved reverse imports. Each declared target has its own explicit endpoint and credentials. [Remote adapter](../sdk/go/remote/README.md) | The peer joins local transport and handlers. The serving Lifetime owns its own handlers and the remote service keeps its own program exit authority. [Disconnect tests](../sdk/go/remote/remote_test.go) | Loopback mTLS and multi-target installation through verified archives. [Remote author workflow](../examples/authoring/remote/README.md), [archive acceptance](../sdk/go/remote/targets_test.go). |
| MCP tools, resources and prompts | Approved unary tools, exact text-resource reads and named prompt queries. [MCP profiles](../sdk/go/mcp/README.md) | The Runner owns managed stdio exit. A remote peer owns its own business settlement while the Host joins its original HTTPS session. | [Stdio and HTTPS adapter suite](../sdk/go/mcp) |
| WebAssembly guests | One approved portable unary query through an import-free transform or a WASI command with isolated stdio. [Guest ABIs](../sdk/go/wasm/README.md) | The original borrow joins a fresh guest. Both profiles enforce time, memory and JSON sizes. WASI bounds its fixed function table. | [Transform acceptance](../sdk/go/wasm/driver_test.go), [compiled Go WASI acceptance](../sdk/go/wasm/wasi_test.go) |
| Static resources | Verified archive resources read as bytes. [Distribution](../sdk/go/distribution/README.md) | A lease and the original Use retain immutable content during access. [Document theme test](../examples/document/app_test.go) | Go filesystem tests and the native document workbench. [Distribution suite](../sdk/go/distribution). |

The public [v0.6.0 release](https://github.com/Tangerg/frame/releases/tag/v0.6.0)
has separate [published-consumer evidence](https://github.com/Tangerg/frame/actions/runs/46377174530).
That run downloaded the release SDK tarball and Python wheel, verified both
archives against their checksums, and consumed the v0.6.0 Go module through
the public proxy and checksum service. Its installed `frame new` generated and
tested the independent native document project.

For v0.7.0 the published-consumer workflow also exercises the independent
Buildcheck policy project and the installed `framedev` with the released SDK
tarball. The tagged run records its outcome. [v0.7.0 published consumers](https://github.com/Tangerg/frame/actions/workflows/published.yml?query=branch%3Av0.7.0).

The [development guide](../DEVELOPMENT.md) gives the commands for a working
tree, committed candidate and exact release tag. Record the platform, artifact
and observed outcome for the command that actually ran.

The [runtime and storage baseline](performance.md) records representative
costs for the public paths and gives reproducible commands.
