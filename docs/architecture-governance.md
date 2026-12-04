# Architecture governance

The review starts at commit `b2ae8cf`, following the three unreleased cleanup
rounds after v0.8.1. The working baseline is that commit's public APIs, wire
formats, packed consumers, and persisted state. The
[changelog](../CHANGELOG.md#unreleased) records earlier compatibility changes.
[Architecture](architecture.md) defines operation and recovery semantics.
This record tracks decisions, evidence and work still open.
The second round starts at the verified first-round candidate `9ff8c4a`.
It uses that candidate's persisted formats and public contracts as its baseline.
The third round uses `6981303` as its stored-data and public-contract baseline.
The fourth round starts at `57a4fd2`.
The fifth round starts at `9c004d2`.
The sixth round starts at `9247c90`.
The seventh round starts at `1e98eee`.
The eighth round starts at `a66d701`.
The ninth round starts at `82c63e7`.
The tenth round starts at `699876a`.
The eleventh round starts at `7947b46`.
The twelfth round starts at `c913b14`.
The thirteenth round starts at `52c86f9`.
The fourteenth round starts at `e3af1de`.
The fifteenth round starts at `77ae377`.
The sixteenth round starts at `740899b` on `main`.
The seventeenth round starts at `f70fba0` on `main`.
The eighteenth round starts at `18447ebe1d91afd1b55f7548571eb2c63eba26bc` on `main`.
The nineteenth round starts at `e5718fc53098cffcad37b1ca577b7452c2b59e8f` on `main`.
The twentieth round starts at `fe60fab3f872bedead5f08a8cb8025c08321b209` on `main`.
The twenty-first round starts at `508ca15c084091385d22afd9ff8d1059cb69e197` on `main`.
The twenty-second round starts at `89cab846e5843bf0a8854f618af1828d2f5d6f38` on `main`.

## Module dependencies

An arrow points from a consumer to an owner it imports or calls. The diagram
groups the SDK implementations and delivery programs at their public boundaries.
`GOWORK=off go list -f '{{.ImportPath}} {{join .Imports " "}}' ./...` gives the
direct Go imports. The initial review compared its results for macOS, Linux and
Windows and inspected the SDK entry-point and relative-import graphs.
The [internal import graph](architecture-imports.md) lists each package or
source file and its direct dependencies. The build verifies the graph against the checkout.

```mermaid
flowchart TD
  commands["Commands and example applications"] --> host["Host"]
  commands --> runners["Managed drivers"]
  host --> core["Frame kernel"]
  core --> value["Value and schema"]
  call["Calling identity"] --> core
  runners --> host
  runners --> archives["Distribution"]
  archives --> host
  database["SQLite"] --> host
  runners --> child["Runner and OS child ownership"]
  runners --> process["Portable process sessions"]
  process --> host
  remote["Remote and optional MCP"] --> process
  browser["Browser Bridge"] --> host
  browser --> database
  browser --> lexical["TypeScript literal emission"]
  generate["Contract publication"] --> lexical
  generate --> core
  browser <-->|Generated browser control| sdk["Browser SDK and React adapter"]
  process <-->|Frame wire| peers["Node and Python SDKs"]
  commands --> browser
```

| Module | Public entry and dependency direction |
| --- | --- |
| `sdk/go/value`, `sdk/go`, `sdk/go/call` | `value` owns pure JSON, codec models, schema and digests. The Go SDK's `frame` package owns methods, calls and lifetimes and imports `value`. `call` expresses calling identity and provenance over kernel values. |
| `host` | `Host`, `Admission`, `Setup`, `Use` and the catalog layer over the kernel. Concrete execution and persistence implementations enter through application composition. |
| `distribution`, `sqlite` | The content Store and authority Store are separate. Both consume Host contracts. SQLite also provides a standalone scoped Database. |
| `sdk/go/process`, `sdk/go/managed`, `internal/runner` | `process.ServeStdio` serves a plugin and `process.Connect` binds an authenticated channel. The managed Host driver composes a supervisor with the Host's attempt store. The private Runner owns physical child exit. |
| `sdk/go/mcp`, `sdk/go/remote`, `sdk/go/wasm` | MCP translates tools, prompts and resources. Remote authenticates exact targets before handing their channel to process. Wasm validates and runs a bounded guest with its own exit contract. |
| `browser`, `contractgen` | Browser owns its bridge operations and Go response projections. Contract publication owns descriptor projections over kernel/value definitions. Both use one TypeScript literal emitter. |
| `sdk/typescript/src`, `sdk/python` | Native SDK primitives support Node and browser transport-specific entries. React adapts browser Use. The Python entry composes contract, Lifetime, stream and peer implementations. Both process SDKs consume the Go-derived portable and process profiles. |
| `cmd`, `examples`, `internal`, `scripts` | Commands compose owners. Examples supply product rules and consume the SDK. The public `sdk/go/retirement` package joins Host, store and execution observations for downstreams. Internal packages own bounded I/O, file operations, literal emission and Runner supervision. Tagged tests in `sdk/go/managed` run the installed SDKs across real processes. |

## Technology choices

| Area | Implementation and configuration source |
| --- | --- |
| Go services and persistence | The standard library supplies HTTP, TLS, filesystem handles and subprocess APIs. `modernc.org/sqlite` supplies transactions and authorizers. The Go module records the toolchain and library versions. |
| Isolated execution | Wazero hosts the Wasm profile. Runner build tags select Unix or Windows process and file primitives. The MCP SDK is confined to its adapter. |
| TypeScript and browser | Native DOM and fetch serve the example workbenches. React is an optional presentation adapter. TypeScript, Vite, Vitest and Playwright are pinned by the npm workspace and lockfile. |
| Python authoring | asyncio drives managed stdio, jsonschema validates portable values, and the wheel declares its dependencies in `sdk/python/pyproject.toml`. The checked-in profiles come from Go. |

## State ownership

| Fact | Authority that can advance it | Projection or evidence |
| --- | --- | --- |
| Contract shape, identity and bounds | `value`, `frame.Method`, `frame.Capability`; the application owns its publication descriptor | Generated Go, TypeScript and Python declarations, schema and wire profiles |
| Saved installation and enabled generation | Original Host transition through its configured durable authority | Catalog membership, captured release and SQLite installation records |
| Provider choice and permission to use it | Application selects policy; Host freezes slots, admits and revalidates against current scope | Binding plan, Setup imports, local browser plan, remote/process handles |
| Registered business owners | Admission publishes the ordered registrations and seals them before relying on an absence | Each retention read captures its owner set and queries their current records |
| Catalog subscription and missed revisions | The Host catalog detaches the original watch on close or overflow | Buffered changes, the final reason and copied watch handles |
| Browser control result and delivery | The original operation settles the grant, publication, refusal or failure. Its receipt reservation records delivery | Detached returned values and replay after the original archive attempt |
| In-flight work and resource release | Original Lifetime interval and close operation | A wait snapshots pending work and failures when it returns. Release proofs and acknowledgements identify the original operation. |
| Local child, remote conversation, browser Realm, Wasm guest | Original runner, transferred session, original document/supervisor, or guest runtime respectively | Journal and exit receipts, session shutdown, Realm proof, durable attempt state |
| Artifact bytes and publisher decision | Verified content Store and application trust callback | Immutable manifest, pinned release digest, read lease |
| Durable approvals, commits and references | Original Store transaction and business owner | Settlement, receipt, recovery barrier, read model, compaction watermark |
| Document source revision | Original file setup owns the root and its admitted reader hashes the bytes | `DocumentRef` in the workbench, queued task and conversion |
| Document and buildcheck results | Document task and publication owners; build engine's captured revision | Task view, downloadable receipt, patch and diagnostics |
| Preview connection and borrow | Original preview connection, session and Runtime Use | Snapshot reply, cleanup operation ID, rendered preview |
| Project reload and converter update | Original `framedev` reload operation and document application update | Development JSON events and workbench status |

## Review inventory

| Area | Evidence and disposition |
| --- | --- |
| UI and design | [Workbench chrome](../examples/document/web/src/style.css) and [plugin-owned document theme](../examples/document/assets/theme.css) serve different surfaces. [Preview connection](../examples/document/web/src/preview-connection.ts) owns the Realm opening. The [preview session](../examples/document/web/src/preview-session.ts) owns the current application borrow. |
| Domain and state | Host, Lifetime and the document task distinguish live work, durable settlement and what an observer can see. A SQLite scoped executor obtains its connection from its live grant. |
| API and portable data | [Document operations](../examples/document/http_operations.go) drive HTTP registration and generated client operations. The [generated process profile](../sdk/typescript/src/node/wire-profile.generated.json) carries its vocabulary, Go message shapes and digest together for Node and Python. Browser and capability projections share lexical rules and each owns its source model. |
| Storage, caches and files | Distribution verifies cached bytes against the manifest. SQLite leases cursors and connection policy to the original transaction. Bounded whole-input reads share the byte limit mechanism. [Local authority locks](../internal/localfile/authority.go) and directory durability serve the content Store, the Runner and SQLite through one owner. |
| Configuration | Constructors own capacities and business composition roots supply targets, credentials and scopes. `go.mod` owns the Go version and module path. The SDK manifest owns the coordinated release and minimum SDK Node version. |
| Errors, recovery and access | [Process wire errors](../sdk/go/process/wire.json) and [browser failure categories](../sdk/go/browser/failure.go) serve separate protocols. Post-dispatch uncertainty and original exit replay remain distinct. Every Go package reports invalid input and exhausted capacity through `frame.ErrInvalid` and `frame.ErrCapacity`. mTLS, publisher trust and workbench bearer policy live at their respective boundaries. |
| Diagnostics | [Retirement view](../sdk/go/retirement/view.go) projects original Host and Store evidence to the workbench and developer command. `framedev` emits its event vocabulary and consumers observe the same operation ID. |
| Build and qualification | The [verification jobs](../.github/workflows/check.yml) check generation drift, isolated module and tarball consumers, wheel interoperability and platform-specific lifecycle evidence. Root npm verification shares one build across its stages. |

## Decisions

### A01. Check dependency direction on all Go source files

One AST pass applies owner-specific rules to production imports and global
consumer/MCP rules to tests as well. Reading the source includes build-tagged
files on every development platform. The Go compiler remains responsible for
cycles. Tests and command composition retain their distinct access to examples.
The exact allowlists are in [TestArchitecture](../scripts/architecture_test.go).

A compiler-only graph check would see one build at a time. Freezing the entire
graph in a golden file would require updates even for legitimate edges. The AST
test enforces only boundaries that already have established owners and reports
the import site when a rule fails.

### A02. Admit complete buffered inputs in one place

`internal/boundedio` owns the byte-boundary algorithm. A one-byte probe after an
exact-limit read keeps the full `int64` range available. Distribution retains
context and capacity classification. Local file reads attach path context to
the bounded I/O error, and the CLI derives its capacity category from that cause.

Keeping the mechanism in distribution would give unrelated commands an archive
dependency. A shared reader that also owned paths and cancellation would force
those policies on callers that receive an arbitrary `io.Reader`. HTTP request
bounds and incremental transport frames have separate contracts.

### A03. Use one SQLite transaction scope to authorize an executor

The callback's scope owns its admitted connection. The executor uses that
scope for statements, child reads and policy changes, and clears it when the
callback returns. The existing Row signal observes expiration while the scope
joins cursors before returning authority to its parent.

Keeping a second executor behind an interface would preserve two fields for
the same grant. Expiring the whole connection instead would revoke siblings
that still hold their own read grant. Each callback expires its own grant.

### A04. Share one SDK build across npm verification

The root `check` command builds through the existing typecheck entry point
and then runs the same test stage that standalone `npm test` uses. Standalone
`npm test` owns its own build. The pack check takes the verified build as input.
Using a cache with freshness rules would add state to a sequential pipeline
that already knows exactly when its output was built.

### A05. Validate the installed SQLite catalog and owner grants

SQLite owns the installed table, index, view and trigger definitions. Frame
compares the catalog with the rehearsed declarations and preserves literal
values and adjacent SQL bytes. Layout at structural boundaries and comments
can change. Rehearsal runs in memory. Seed statements affect persistent data
only when the Store is created. [SQLite schema table](https://www.sqlite.org/schematab.html)

An owner row records its admitted table and view write set. This detects grant
reassignment even when the installed catalog is identical. The earlier source
digest bundled layout, bootstrap instructions and grants into one value.
The new store format records the grants next to their owner and uses a fresh
data directory for earlier stores.

### A06. Keep interpreter exits outside request settlement

The Python request worker sends a reply after classifying a result, refusal,
ordinary exception or cooperative cancellation. Stream cleanup still joins
the admitted callback, and an interpreter exit propagates through that cleanup.
The subprocess regression observes both a unary exit status and a streaming
interrupt. Ordinary late stream completions still preserve the original failure.

### A07. Separate browser projection from capability publishing

The bridge and publisher share JSON-safe TypeScript strings and property-key
rules through `internal/tsliteral`. Its computed keys keep names such as
`__proto__` as own properties. All renderers and syntax tests use this one
implementation. The `contractgen` projection APIs expose complete generation.
The architecture test pins the browser package's dependency direction.

Moving the entire browser projector would require a public API migration.
Duplicating the lexical functions would let two emitters drift on Unicode and
runtime keys. Extracting the shared syntax removes the publisher dependency
while keeping each projection with the model it publishes.

### A09. Give the remote test Host its own lifetime

The remote fixture closes its Host and Use owner during test cleanup. Each
request or cleanup wait keeps its existing deadline. Sharing the first
operation's deadline with the Host let that timer retire later requests while
the fixture was still using the Host. Extending the timeout would preserve that
coupling and postpone the same failure.

### A10. Keep diagnostics within the author client's trust model

The browser author client reads ordinary Error fields and keeps bounded UTF-8
text diagnostics. Its application observer remains optional. Synchronous
throws and rejected results are recorded by that application's observer
boundary using native Promise handling. The control pump keeps its own
observer failure policy.

### A11. Admit replay through the original browser control operation

One replay rule covers the operation kind, Realm and request digest before a
caller can observe a result. Snapshot capture and close share a lease identity
and use the same rule when close reloads an archived operation. The operation
owns its ID for receipt reservation, completion and result delivery. Both
acquisition paths hand their admitted plan to the same Host borrow and grant
delivery.

### A12. Keep the preview's current borrow in its session

The preview session serializes its mount and recovery actions. Its current
snapshot ID, acquisition request and mounted Use are successive states of the
same borrow. A lost capture or close reply retains the original Snapshot ID.
An uncertain grant retains the original request and settles it before the
session can start another selection.

The removed snapshot helper cached capture replies and serialized its own
calls. The workbench's actions never consumed those guarantees. Recovery now
lives at the same boundary as selection and release.

### A13. Package one process wire profile per SDK

The Go process package combines the vocabulary and limits from `wire.json`
with the shapes of its message types. The generated profile carries both
projections and their existing digest. Node and Python consume that one
artifact. The Go programs that want the published ceiling read it from
`process.MaxFrameBytes`; application-specific budgets remain configurable.

One profile keeps the digest and the values it describes together across
generation, packaging and installation. A vocabulary-only copy is no longer
needed in either SDK.

### A14. Enforce direction across execution and publishing packages

The existing Go import check now covers distribution, contract publishing and
the local process, remote, MCP and Wasm adapters. Local process consumes the
Runner and durable attempt owner. Remote and MCP use the process contract.
Wasm uses its own guest runtime. Contract publishing remains independent of
execution and the workbenches.

The same source walk applies to platform-specific files. The compiler checks
actual Go package cycles, and the artifact workflows exercise the SDK entry
points in independent consumers.

### A15. Scope verification deadlines to the operation under test

The first full race run exhausted fixture-wide timers while the Host capacity
test was arranging its Store and the document bootstrap test reopened a Store.
Both cases passed independently. The capacity test and document fixture now
use the test context. The converter observer and explicit shutdown waits keep
their own deadlines.

### A16. Keep the test dependency within its declared range

The lockfile's WebSocket library is used by the DOM test environment. The npm
audit reported one high-severity advisory for the locked version. The
dependency's existing range admits the patched version, so the lockfile is
the only package input changed. A clean install and audit then reported zero
known vulnerabilities in the dependency tree.

### A17. Use the standard boolean flag for one-shot development

Browser and process author commands use Go's flag package to admit `-once`.
The shared session loop uses that choice to wait for the initial operation
or to start the interactive watcher and command reader. A custom bool
parser and a private mode enum are gone.

### A18. Validate and order exact provider graphs together

The binding's provider walk validates reached units and orders each after
its providers. Validation requires every stored unit to be reached. A setup
or capture projection uses the same walk from its selected roots and copies
the reachable result. Accepted-record preparation uses the order returned
by the original admission check. Persisted binding identity still comes from
the canonical document, whose ordering serves serialization.

Declaration resolution still chooses providers and captures the candidate
reads as part of planning. A generic traversal for both paths would have to
expose those decisions as callbacks. The shared walk consumes only frozen
edges and handles validation and projection without another graph model.

### A19. Confirm the settlement already read by the transaction

Installation confirmation identifies the original pending receipt directly
in the validated settlement ledger. Normal confirmation and restoration
advance the exact settlement in that same transaction through a single
state transition. An already synchronized receipt requires no further
state write. A later transaction starts from a fresh ledger read.

The previous sequence query and per-receipt reread repeated work already
completed under the same transaction. This migration keeps the retained
interval checks and requires a single matching receipt before confirmation.

### A20. Generate browser refusal categories from the protocol owner

Each Go control problem defines whether it proves that its own request was
refused. The TypeScript SDK projects that classification from the same
generator that publishes the codes and message shapes. HTTP status alone
lacks this information. A stale binding and an unconfirmed exit both use
status 409 and carry different settlement evidence.

### A21. Capture document revisions through the admitted file reader

The workbench used to reopen the directory named in a SQLite installation
record. A disabled file installation could still supply a reference. Both
reference capture and exact reads now use the root owned by the original
file setup and borrowed through Host. The native author sample shares the
same bounded reader with its own byte budget.

An extra lookup service would give the file owner two contracts and change
installed unit declarations. The existing native file contract can provide
both operations. Go consumers move to methods on the rooted reader. Existing
durable task bindings still resolve the same native contract and use its
exact revision check.

### A22. Release the SQLite authority through its held file

Database shutdown closes the original lock handle after joining the
transaction pool. Platform files govern acquisition, including the Unix
sidecar and Windows sharing rules. Their three release wrappers all called
the same file method and have been removed.

### A23. Use one complete-input byte limit for reads and copies

Buffered reads, Runner executable snapshots and document publication copies
all use the same bounded transfer. When the input fills the limit, the transfer
probes for another byte without writing it. Each caller still owns what to do
with partially staged bytes and how to report admission failure. The Runner
can remove its separate overflow refusal because the copy no longer adds one
to the configured limit.

### A24. Mount both author commands from the same Realm operations

The browser author package owns the activation and seal routes, their request
models, credential admission and response status. Both `authorhost` and
`framedev` mount those operations. The generator projects the declarations from
that same table. Each request captures one Realm and release, so its credential
check and dispatch refer to the same target during a reload.

Keeping individual handler functions would still require each command to
wire its own authorization and route table. The two commands only supply their
different target lookup. The standalone activity route keeps its own operation
and uses the same credential check.

### A25. Keep snapshot cleanup evidence only for an admitted capture

The workbench records the new snapshot ID before dispatch. The generated
control refusal classification can prove that this first request never
created its lease. Such a refusal clears the pending state. A missing reply
keeps the original identity for the existing close and replay path.

The live workbench test reproduces a close for a refused capture against the
Go Host. That close unnecessarily claims an operation receipt. The test also
loses a successful capture and its first close acknowledgement and observes
the same ID on both cleanup requests.

### A26. Check the author route and operator projection boundaries

The Go import gate permits the Runner to use the shared bounded transfer.
The browser author boundary may use the browser and Host contracts.
The retirement view reads Host and SQLite evidence and
the shared workbench HTTP server only uses the standard library. The same
gate checks these edges across build tags.

### A27. Admit task intent before I/O and read its definition through one model

Both task creation paths validate a task name before capturing a binding.
Queue validates before file access, and explicit preparation admits the
caller-provided source revision. The task name uses the kernel's name rule
directly. The Host installation identity belongs to installations.

Task observations and installation retention decode and validate the same
stored definition. The retention query selects nonterminal states from the
same vocabulary as the SQLite schema and HTTP projection. This keeps the
range filter in SQLite and avoids loading finished task definitions.

### A28. Keep browser handle types and construction with their owners

Execution resources declare the handle they construct. The Use admission
module owns its grant, the original handle and the handle's access check.
Runtime coordinates those owners and the browser SDK entry point exposes
both types. The source graph used to point from those owners back into
Runtime through type imports. The scoped Oxlint rule checks the dependency
direction, including type-only imports.

### A29. Stage distribution files through the bounded transfer

Archive extraction and directory import now stream into the private staging
tree. The input boundary owns cancellation and limit classification. The
path inventory admits names at traversal, so staging can remove its second
lookup of the same path. Verified tree validation, trust and publication
still consume only the completed stage.

The existing publication benchmark measured about 12.9 MB/op before and
9.26 MB/op after for the 16-file, 1 MiB fixture. The 4-file, 16 KiB fixture
increased from about 322 KB/op to 420 KB/op with the standard copy buffers.
Each individual staged transfer now has bounded working storage regardless
of artifact size. The samples did not establish a timing improvement.

### A30. Give supported MCP profiles one session owner

Tools, prompts and text resources build the same session binding. It opens
the approved transport, runs the profile's admission and owns the SDK
client's terminal observation and join. The tools catalog retains its
bounded page discovery, schema matching and refresh guard. Query profiles
keep their exact targets and validate the advertised capability.

Stdio and HTTPS need distinct transport admission. They now use the same
session implementation after that boundary. The two specialized connection
implementations and their internal interface have been removed. Twice-run
race suites exercised both transports, replay behavior and session release.

### A31. Publish the retained Go candidate after qualification

The consumer always builds and tests a temporary local proxy. When `--proxy`
requests a retained output, the verified directory is renamed to the chosen
destination after the final requested check. Its staging and destination
share a parent filesystem. The destination identifies one candidate and is
new when requested.

Previously an install failure could leave a complete-looking proxy at the
published output path. The CI regression forces that failure after archive
assembly. A managed Go consumer also verified successful publication and
refusal to reuse that output path.

### A32. Capture artifact facts during one bounded transfer

The distribution package derives digest, size and mode from one opened
artifact. Store verification and executable validation stream through the
digest, while build and read retain the bytes required by their results.
Build records the declared archive mode alongside the captured bytes and
uses that value in each ZIP header. The executable lease uses its original
selected artifact through validation.

Verified acquisition allocated about 4.44 MB/op before and 0.76 MB/op after
for the 16-file, 1 MiB fixture. The 4-file, 16 KiB fixture went from 163 KB/op
to 117 KB/op. Its median acquisition time rose from 0.46 ms to 0.62 ms in
the three samples. The public CLI produced identical ZIP bytes, inspection
output and published receipts for a multi-artifact release built from the
same input.

### A33. Clear a preview opening refused at application admission

The workbench preserves the generated application failure's code when the
HTTP boundary decodes it. The Go admission handler returns
`unauthenticated` before dispatch. A refusal on the first opening restores
the idle state, so the UI stops requiring a Realm proof for that attempt.
A later refusal leaves an earlier uncertain operation available for replay and
release. Transport and decode failures keep their original causes.

The new regression reproduced an unload guard after the first refusal.
Its companion verifies that a refused retry keeps the earlier opening ID and
releases its Realm through the existing proof path.

### A34. Claim author state when the directory is created

Browser and process development share one directory claim. A requested path
needs an existing parent and is created exclusively. A temporary path is
still created by the operating system. Browser and process setup receive the
resolved claim and use it directly.

Process state must live inside the project because the staged Node module
resolves the project's installed packages. Path admission now happens before
directory creation. The baseline accepted a second claim while the first
directory was empty and created process state outside the project before
refusing the session. Both cases passed under the race suite after migration.

### A35. Verify captured archives without a writable staging tree

Verification and import share entry admission over the same digest-pinned ZIP.
The archive owner admits paths, compression and total size before decoding any
entries. Standalone verification reads the manifest and measures each artifact
directly. The Store stages the admitted entries, verifies the actual tree,
consults publisher policy and seals the original directory before publication.
Both readers use the same exact manifest inventory and artifact comparison.

The baseline needed a writable temporary directory even to return a verify
receipt. The new regression runs with a missing temporary directory. The
expanded-size boundary, invalid paths and executable mode agreement run through
both entry points, alongside the CLI and Wasm race suites.

Across three measurements, the 1 MiB verification fixture took a median of
6.15 ms before and 1.45 ms after, with allocations falling from 5.55 MB to
4.95 MB per operation. The 16 KiB fixture took 1.12 ms before and 0.185 ms after.

### A36. Join the original Uses selected by an observed browser exit

Durable exit evidence owns the proof identity. The Bridge tracks only whether
the proof has closed local Use admission. It keeps the original live owners
selected for confirmation through the durable settlement pass. The old
second lookup, proof identity assignment and resource confirmation are gone.

A parent still fences live descendants before it reads durable records.
Confirmation of all covered live owners still occurs before the first join,
so a parent's settlement can wait for its descendants. The focused race
suite passed three runs, covering descendant fencing, an unobserved child
grant, replay and recovery without another execution.

### A37. Freeze catalog reads and selected member identities once

One Point snapshot contains its revision and candidates. Native candidate
reads, browser projections and selection admission read that same entry.
Capture validates the original selection provenance, then retains its read
revisions, selected member identities and exact graph. The captured plan
releases the full snapshot and per-member metadata and graph projections.

Every Use reads the same immutable selection membership from its plan. The
previous acquisition rebuilt the member IDs for each Use, and the preparation
path built a full catalog projection merely to recover each selected identity.
The Host race suite checks revalidation of captured empty and populated
Points, provenance and the independence of Uses acquired from one plan.

### A38. Register one immutable declaration per contract key

A Host indexes one declaration by kind, name and version. Lookup checks the
complete reference, including mode and the digest established by the
constructor or descriptor admission. A typed registration can supply the local
Go binding of an existing descriptor. Replacing the entry leaves an in-flight
reader with the exact declaration it captured. An incoming descriptor carries
no authority to erase a typed binding.

A registration batch stages its touched keys and publishes them together after
every conflict check succeeds. Export preparation, metadata validation and
Event delivery read that same entry. This removes the digest and local-type
indexes, the embedded definition and a second byte comparison of descriptors
whose identity has already been admitted. Cloning the whole registry for each
batch would also provide atomicity, at a cost proportional to unrelated keys.

### A39. Stream the retained ledger and return only pending settlements

The ordered scan validates every retained sequence, request digest and state.
It records the synchronized prefix while reading. Reopen, recovery and
compaction consume those bounds. Installation confirmation and the public
pending query collect unsynchronized records and expose them only after the
complete scan succeeds. A confirmed commit's opaque evidence stays in SQLite
until someone requests that original receipt. A noncommitted row still exposes
any illegal evidence to the integrity check.

A SQL filter on pending states alone would omit corrupted synchronized rows.
Keeping the former full receipt slice also made unrelated callers retain every
evidence payload. On a temporary Store with 128 synchronized 64 KiB receipts
and one pending intent, three 200 ms samples of public `Owner.Pending` gave
median allocations of 16,897,516 and 78,974 bytes per call before and after.
Median time fell from 4.88 ms to 0.155 ms on the local arm64 machine.

### A40. Admit development commands from the completed reload

The operation records its result before emitting the terminal event. Query and
reload now consult that recorded completion under the operation lock. The
reporting channel joins the writer for shutdown and orders the next operation's
first event after its predecessor. An observer's deadline belongs to that wait.

The earlier admission check used the writer's return as permission to accept
the next command. Holding that writer after delivery reproduced a rejected
query and a second reload returning the first operation's ID. The regression
checks both commands and the order of their events. Closing the channel before
writing would let one-shot shutdown overtake the terminal event.

### A41. Encode Runner controls from their admitted payloads

Each envelope declares its wire members once. The sender supplies the typed
request or result and error code to one JSON encoder. The receiver reads the
original JSON members before admitting the operation-specific type and
evidence. A successful acknowledgment has its wire value directly.

The former sender encoded the payload and sometimes the error separately,
then passed those bytes through another encoder. Nine request variants and
seven replies captured from both revisions were byte-identical, including
a refused launch carrying its original observation. Three 200 ms samples of
a 16 KiB launch argument reduced median allocation from 37,308 to 18,824
bytes per call. The exact request boundary and the receiver's rejection of
missing, null and mismatched evidence remain under the Runner control tests.

### A42. Read development and Runner lines from the bytes received

Both readers require one complete newline-terminated message and retain any
following bytes for the next operation. The shared bounded reader inspects the
available buffer and reserves one byte for the terminator. Runner maps size
refusal to its control capacity error. The development Realm reports
`input exceeds its read limit` for an oversized line. A short read that ends
without a complete line still returns the underlying EOF or read failure.

The old development reader allocated its full 16 MiB admission ceiling for
each Realm. In three 200 ms samples of reading a real file containing the
startup announcement, median allocation fell from 16,784,998 to 9,274 bytes.
The old Runner also read again after an unterminated request had filled the
entire budget. Its regression uses a reader that reports whether that extra
read happened. The stdio peer checks a limit negotiated during the session,
and MCP validates whole JSON-RPC objects before delivering bytes to its SDK.
Those readers retain their own transport contracts.

### A43. Release the content directory when its final claim exits

The Store mutex already protects its phase, accepted I/O count and release
leases. Starting shutdown or releasing the last operation or lease can now
observe the drained state and start the one directory close. The close result
is still delivered on the original completion channel. A cancelled waiter
cannot stop the release.

The former close worker waited for a broadcast after every I/O or lease
release, replacing a channel even while the Store was open. The public
`Store.Path` benchmark went from 36 to 35 allocations per call. Existing
tests exercise a successful import that issues a lease while draining. The
refused-removal regression covers the final operation leaving without a lease.

### A44. Admit the complete control before starting a Runner

Direct and auto-starting clients now use the same command methods and encode
the same complete request before dialing. A daemon joins its single startup
at that boundary. Its readiness channel identifies the original startup, and
the closing state starts its one shutdown. The eight duplicate command
implementations, the started flag and two once guards are gone.

The former daemon validated a launch's fields before startup and delegated
its size check to the direct client afterwards. A valid launch over the wire
limit consequently attempted to execute the configured Runner. The regression
uses an absent executable and verifies a capacity refusal with the original
request's nondispatch proof. The two-connection attachment joins startup once,
and both controls retain their own wire acknowledgments.

### A45. Keep the original browser grant with its Use

The Bridge creates one grant and retains its immutable object list for the
live Use and its completed acquisition. A caller or receipt receives a
detached list. Publications contain only value fields and copy directly.
Event routes retain the original Use and their two admitted endpoints.
Validation compares the presented grant outside the Bridge mutex and checks
the original Use is still live before consulting the Host.

Encoding and decoding JSON to copy these values rebuilt objects already
admitted by the Host. For a 32-object grant replay, three 200 ms benchmark
samples gave a median of 54 allocations and 15,386 bytes per read before
the change and one allocation and 4,864 bytes afterwards. Mutating a returned
grant or event route cannot change the original or its replay.

### A46. Reuse exact-number decoding rules during shape admission

The value package uses the same private decoder options when checking scalar
fields, decoding their enclosing document and compiling bounded schema input.
The standard library's decoder set caches its type dispatch concurrently.
Previously every scalar built a fresh set and discarded that cache.
`Numbers()` continues to construct separate options for external consumers.

The public `DecodeValue` benchmark combines 32 unsigned integers, exponent
notation and an opaque identifier above the exact IEEE-754 range. In three
200 ms runs the median fell from 895 allocations and 46,703 bytes to 453
allocations and 21,032 bytes per document. Existing codec boundary tests
also cover overflow, custom decoders and a rejected shape leaving its
destination untouched.

### A47. Withdraw only an authorized content tree

The exclusive Store and its admission gate serialize retirement names. After
checking leases, retention and recovery, the Store renames the original
directory to a fresh unoccupied sibling. Only that successful rename passes
an inode identity to cleanup outside the gate. A namespace sync failure still
returns both the failure and that cleanup obligation.

Previously every removal created, opened and later deleted a placeholder,
even while the retention policy was still deciding. The held-retention test
observed that directory on the previous implementation. A separate test
checks that an occupied destination and the original release both survive a
refusal. Staging now claims its own random name with one exclusive directory
creation. The shared prefix parameter and arbitrary 32-attempt loop are gone.

### A48. Record the first release of a stored Use in one transaction

Host retirement and delegated Realm recovery both settle the same approval
row. Both now call one transaction to validate the original record, compare
the exact bytes on replay, and write the first release proof. The existing
proof type identifies which authority supplied it.

The Host's completed close can settle an absent row. Realm recovery requires
the original approval from an earlier Host epoch, for that Realm and execution.
The two public entry points check their respective evidence before opening
the transaction. A close and reopen test confirms those distinct conditions,
replays an original Realm proof and refuses both a different exit and a later
Host proof. The rollback and corruption cases exercise both entry points.

### A49. Use the admitted wire model throughout a typed read

Each decode resolves the destination's type graph before invoking any codec.
The same graph supplies field names, element types and the intersection of
all declared enum constraints while traversing the document. Its lifetime
is one call. A process-wide reflection cache would give declarations a new
lifetime and would require coordination across callers.

Field and member-set projections also use the admitted model. The previous
implementation inspected private Go fields after admitting a custom codec
and panicked for a valid object codec. Pointers to an object now expose that
object's fields. A string-encoded digest has no object fields. The checked-in
wire generators already request their published models.

The baseline consulted a digest's model 3 times for a singleton and 65
times for 32 digests. The regression observes one call for either input.
Recursive values, intersecting enums, exact numbers and refusing a whole
document before invoking its first codec retain their behavior.

### A50. Share frozen binding data inside the Host

A declared plan owns its resolved roots and provider choices. Restoration
detaches the graph received from the business record. From those two entry
points the Host only reads binding data during preparation, publication,
selection and acquisition. A catalog member keeps the frozen units needed
for capture. The selected roots and execution identities belong to the
capture. Holding a candidate does not grant or retain a running execution.

The alternative of interning whole graphs would require a new index and
lifetime. Sharing these existing values removes copies at seven internal
handoffs. Setup, plan, activation, Use and durable approval boundaries still
give callers their own mutable data. A test mutates graph roots and nested
providers returned to callers and the business record itself, then checks
the original Use and two captures against their original identities.

### A51. Publish the ordered business owners at registration

Admission captures an owner's ID when it registers and publishes a fresh,
ordered slice after validating the entire batch. Retention queries take
that slice under the lock and call the owners after releasing it. An
unused check captures and seals the same registration in one critical
section. Every query still reads the owners' current business records.

The earlier map repeated the registered ID and required a copy and sort on
every read. Keeping a sorted index alongside that map would leave two
structures to update. A reentrant storage read now has a test that registers
another owner during enumeration and observes it only on the next query.
With 32 empty owners the benchmark fell from 1,152 bytes per read to zero.

### A52. Publish the watch close reason when detaching its Host

The catalog already detaches the subscription from its Host exactly once,
under the Host lock. Publishing the terminal reason before that atomic store
lets any copied handle read the reason, even while the last delivered
revision is still buffered. The separate private completion channel had no
waiters and duplicated this transition. The public change stream still
delivers buffered revisions and closes on that same transition.

### A53. Format canonical JSON into its own destination

The standard formatter can read the caller's bytes and append the canonical
document to a fresh destination. That removes the protective copy needed by
in-place formatting. Object ordering, shortest string escapes and exact
numeric lexemes still come from the same formatter and options. A test
checks that parsing leaves the input spelling intact and that overwriting
the input afterwards cannot change the admitted value or its digest.
For an indented document fixture the allocated bytes fell from 224 to 160.
An already compact document kept the same two allocations.

### A54. Replay the original control operation's settled result

A grant or publication replay waits for the original archive attempt to
finish, then reads the immutable business result. A cancelled observer
can stop waiting independently. The original response and its replays
use the same projection. The Bridge still locks session, publication
and lease membership. Reacquiring that lock solely to read a completed
operation imposed an unrelated dependency on every replay.

The concurrent replay test holds the archive open after a grant is
accepted, cancels another observer and checks the first receives the
original grant after completion. Existing receipt tests exercise detached
grant objects, publication refusals, interruption and archive uncertainty.

### A55. Share callback failure inputs across SDK contract tests

Lifetime and the browser control pump use the same callback observer.
Their tests repeated all four failure inputs, including the sequence of
rejections from one thenable. A test-only fixture next to the observer now
owns those inputs. The pump suite still checks shutdown and error delivery.
The Lifetime suite checks the original release evidence and late observers.
All 34 tests in the two suites passed before and after the migration.
The published SDK tarballs were byte-identical and contained no test fixture.

### A56. Bound the enclosing callable descriptor before compiling its methods

The standalone method and capability constructors each check their complete
encoded envelope. Both inspect raw schema fields before encoding because a
large whitespace-padded field can shrink during marshaling. After the capability
has passed those checks, it compiles the admitted fields directly. Re-entering
the public method constructor used to rescan each field and encode and check
each nested method a second time. Tests cover raw field size at both entry
points and two individually valid methods whose combined envelope is too large.
A differential review also exercised an invalid name paired with an oversized
field. The enclosing capability reports its raw budget failure first. The
standalone method checks its header first. Each constructor now retains that
ordering while sharing the same compilation path.

### A57. Query portable schema vocabulary at its owner

Go schema admission and contract publication both read individual keyword
rules from `value.LookupSchemaKeyword`. Each result is a small value.
`ProfileSchema` materializes a detached map for consumers publishing the
complete dialect. This removes the profile field from both the admission graph
and the generator's reference scope, along with a scope-only constructor.
Mutating an exported profile cannot change the next profile or schema verdict.

### A58. Admit Node schema keywords on the resolved graph

The Node SDK indexes schema positions to resolve references and bound the
engine's work before compilation. Keyword admission now consumes those
indexed nodes directly. The previous second recursive traversal rediscovered
every child and repeated object, boolean and enum checks. The index includes
unreferenced definitions and excludes application values in annotations and
constants. The Go, Node and installed Python SDK suites exercise those two
boundaries using the same corpus.

### A59. Publish schema declarations in one canonical order

After resolving root and nested references, the projection owns a sorted
sequence of named nodes. Go and TypeScript consume that sequence for symbol
allocation and output. The renderer no longer needs a retained reverse name
index or five separate sorts of the same definitions. Original JSON Pointer
paths still identify method frames. The capability already orders the methods,
and inspecting a local definition for an alias only needs its admitted body.

Six public CLI inputs produced 36 byte-identical files across the round-nine
and round-ten binaries. They include the process and Python examples, duplex
streaming, and two orders of colliding method names with a nested reference.

### A60. Generate and verify the source dependency map

The previous nine rounds rebuilt the import table outside the repository. The
same import change could pass the language checks and leave the published map
stale. The repository now uses Go's package loader, the existing Prettier
TypeScript parser, and Python's AST and topological sorter. `make check-imports`
runs inside `make check`. There is no additional package dependency.

The map shows two relative imports whose targets arrive during project assembly
or bundling. They used to disappear from the source inventory. The author
project builder and browser build own those paths, and standalone consumption
tests exercise the resulting modules. Separate cycle and drift controls ran in
a source archive so verification works independently of Git metadata.

### A61. Let concurrent worktrees wait for the Go lint gate

A complete verification run passed Go races and vet, then failed before
analyzing any source because another lint process held the machine-wide lock.
The pinned linter's default acquisition window is five seconds. Its native
`allow-serial-runners` setting lets a second checkout wait for that lock.
The linters and their concurrency within each run keep their original settings.
A private temporary lock reproduced the old refusal. The configured command
waited beyond the old deadline and passed after the holder released it.

### A62. Build the Python validator class once for the portable dialect

Every Python schema used to extend the same Draft 2020-12 class and check the
same generated keyword table. Only its compiled patterns and reference targets
belong to the individual schema. The SDK now creates the class at module load.
Each instance owns its document and evaluates patterns from its own graph.
Two simultaneously admitted schemas exercise separate property and value patterns.

### A63. Bound the public Python method descriptor at its own entry point

Python's standalone `Method` verified its schemas but accepted a complete
descriptor larger than the published limit. The capability entry point already
bounded its enclosing document. Each public constructor now captures its own
envelope and compiles the captured members through the same implementation.
Tests exercise the exact byte limit, one extra byte of prose, and two valid
schemas whose combined method exceeds the limit.

### A64. Capture and measure Python application values in the same traversal

Every Python input, output and stream chunk was encoded to text, parsed back
into a tree and measured again before schema evaluation. The bounded traversal
now returns a detached value with the size used by its validator. Measurement
alone visits containers without allocating a copy. Original numeric lexemes
and the distinction between booleans and integers survive capture. Descriptor
byte limits still use the actual JSON encoding. Incoming JSON text retains its
own syntax, duplicate-member and raw-byte checks.

### A65. Compile Node methods from their capability's frozen descriptor

The published Node entry creates callable methods through `Capability`. After
capturing, budgeting and deeply freezing the whole descriptor, it used to
repeat those three operations for every member. A member now compiles its
schemas from the original frozen entry. The method handle still seals its own
validator and identity. Four internal test suites now construct methods
through the same entry point that installed plugin authors use.

### A66. Materialize close evidence when an observer returns

Both Go close waits cloned failure evidence and enumerated all pending
resources on every wake. On a dependency chain each cleanup wakes the observer
again. The shared wait loop reads the original close state under its lock and
projects one outcome at return. `Wait` may return stationary missing proof.
`WaitReleased` continues until physical release or cancellation of the wait.
Both keep the owner's settled result ahead of a cancelled observer and return
a detached snapshot when the observer leaves early.
An independent mutation made both waits return stationary missing proof. The
release-proof test now distinguishes that mistake from observer cancellation.

### A67. Check the combined Go package graph for cycles

Go accepts a dependency from A to B on macOS and from B to A on Linux because
each build sees one direction. The published architecture map combines those
edges across platforms. A two-package source fixture reproduced a cycle that
the old map writer accepted. Every language graph now goes through the same
cycle check when its summary is built, including the combined Go graph.

### A71. Own exclusive authority locks and directory durability in one package

The content Store, the Runner and SQLite each carried their own `flock` and
Windows sharing-mode code, plus their own directory sync. Each copy decided
which file errors meant contention. `internal/localfile` now provides
`LockFile`, `LockDirectory`, `AdmitFile` and `SyncDirectory`. `ErrLocked` is
the only failure an owner may turn into its own contention category.
On Windows both directory owners hold the same `.frame-lock` name, and the
lock checks that its pinned file is the one in the directory. The architecture
test rejects a `Flock` call outside the package.

### A72. Stream content digests through value.Digester

Six streaming callers hashed with `crypto/sha256` and then converted the sum
with `value.DigestOf`. The hash algorithm that defines a `Digest` was named in
every caller. `value.NewDigester` is an `io.Writer` that returns the `Digest`.
The architecture test allows `crypto/sha256` only in `value` and in the
browser credential signer, which computes an HMAC rather than a content digest.

### A73. Delete exports that have no caller outside their package

An alias-aware AST scan of every importer in this module and in a downstream
consumer found three exported helpers used only inside their own package:
`distribution.ParseManifest`, `frame.ProfileDescriptors` and
`value.PointerName`. Tests now use the internal parser or the profile entry
point that callers use. The `removeSealed` test cleanup moved out of
production code for the same reason.

### A74. Report invalid input and exhausted capacity through frame categories

`distribution` returned both `distribution.ErrInvalid` and `frame.ErrInvalid`
for an invalid release, depending on which file detected it. `contractgen`
and the distribution capacity limit also kept their own sentinels, so the CLI
classifier had to match four values for one category. Every package now
returns the root categories. The architecture test rejects package-level
`ErrInvalid` and `ErrCapacity` declarations outside the root package.
`distribution.ErrIntegrity`, `distribution.ErrUntrusted` and the remote,
Runner and SQLite sentinels name distinct conditions their callers act on, so
they remain.

### A75. Pass archive drivers the release, not a second copy of the unit ID

`ValidateArchiveUnit` received the unit ID in the `UnitRef` and again in the
`Unit`. Each built-in driver compared the two, although distribution built
both from the same unit. The drivers also rechecked the profile that the Host
uses as their dispatch key. Wasm rechecked a module entry that the verified
manifest had already proved. The interface now receives the `ReleaseRef`.
Drivers that key targets by unit build the `UnitRef` from the unit, and the
impossible checks are gone.

### A76. Assert each optional Host interface at its implementation

The Host detects durability, Realm binding, export validation and archive
validation by type assertion. If a method drifts from its interface, behavior
changes silently instead of the build failing. A75 reproduced this: the
distribution test driver stopped implementing `ArchiveDriver`, and the only
symptom was a runtime refusal. SQLite asserted two embedded parts of
`framehost.Durable` but not its `Epoch` or `Admission`. It now asserts
`Durable` itself. Every built-in archive driver and the browser Bridge also
assert their optional interfaces at compile time.

### A77. Classify an oversized input as a capacity failure at its source

Five callers translated `boundedio.ErrTooLarge` into `frame.ErrCapacity`
themselves, including a CLI wrapper that did nothing else. `ErrTooLarge` now
wraps `frame.ErrCapacity`, so the mechanism owns its category and those
translations are deleted. `contractgen` still reports an oversized descriptor
as invalid portable input. The bounded-read test keeps the property that a
cancellation is never reported as capacity.

### A78. Publish closed vocabularies to generated clients

`framehost.CommitState`, `framehost.InstanceState`, `framehost.AttemptState` and
the retirement `Source` were closed in Go but reached the value model and
generated TypeScript as `string`. Decoding accepted an unknown member. The
document web client compared HTTP failure codes against literals that nothing
checked: Go wrote them inline in `describeError`, and the client repeated them.
Each type now publishes `JSONSchemaEnum`. SQLite validates a stored attempt
state against that same list. The HTTP failure body is `APIFailure`, with a
closed `FailureCode` whose constants `describeError` uses. A misspelled code
in the client now fails the TypeScript build.

### A79. Own the serve-and-drain loop of local workbenches

The document workbench and the authoring host each repeated the same
`http.Server` loop: serve in a goroutine, wait for the owner or a failure,
then drain within a private timeout. Only one of the two dropped
`http.ErrServerClosed`. `workbenchhttp.Serve` now owns the loop and its drain
bound, and both commands call it. The developer command keeps
`workbenchhttp.New` because it has to shut the server down after its Realm
and before its Store, under its caller's deadline.

### A80. Check hand-copied lists against their owners

Go cannot enumerate a type's constants, so every `JSONSchemaEnum` list is a
second copy of its vocabulary. A constant missing from the list would be
refused by every schema and generated client. The architecture test now
requires each list to name exactly the constants declared with that type in
its package, and never a literal. The Windows and process CI jobs select
tests by name, and `go test -run` accepts a pattern that matches nothing. The
same test now fails when a workflow selects a test name that is not defined.

### A81. Ratchet handwritten function complexity

Nothing stopped a function from accumulating branches. `gocognit` now caps
production Go at cognitive complexity 30, and oxlint caps handwritten
TypeScript at cyclomatic complexity 15. Both are the maxima at the time they
were set, so either ceiling can only come down. Cognitive complexity is the
Go measure because it charges for nesting rather than for flat early
returns. Generated matchers and tests are exempt: their branches follow a
wire model or a list of assertions. oxlint replaces a parent configuration
instead of merging it. The browser SDK's import rule therefore extends the
root configuration, and both example workspaces lint against it.

### A82. Let the browser workflow script own every Chromium check

The test standards name `scripts/check-browser-workflows.sh` as the entry
point for browser-owned behavior. CI ran the controlled development loop in
Chromium as a separate step after the script, so a local run of the
documented entry point skipped both Chromium development scenarios. The
fourteenth round's verification was such a run. The script now runs them
whenever `FRAME_CHROME_EXECUTABLE` is set, and CI calls only the script.
`make example` depends on `make test-dev` instead of repeating its commands.

### A83. Let the SDK manifest own the Node floor

The SDK manifest declares the supported Node floor, and the packed-consumer
job tests at that version. The private root manifest declared a weaker
floor of 24.0.0 that nothing read, and four documents repeated it as
"Node 24+" in six places. npm already warns when a workspace's `engines` is not met, so the
root declaration is gone. The documents now name the manifest field, as they
name `go.mod` for Go. Two environment overrides, `FRAME_DOCUMENT_WEB` and
`FRAME_DEPENDENCY_PROXY`, had no writer and no documentation. The browser test
serves its own build output, and the consumer script honors `GOPROXY`.

### A84. Give the workbench palette one owner

The document workbench stylesheet repeated each color at every use. White
also served two roles: surfaces, and text on the accent. The palette is now
a set of named custom properties on `:root`, and every rule refers to a color
by its role. Resolving each `var()` back to its value reproduces the previous
stylesheet byte for byte.

### A85. Name the incompatible schema refusal and the poll wait once

SQLite wrote the refusal for a mismatched schema shape twice, once for its own
tables and once for an application schema. Both paths now return one value.
The Bridge's waiting Poll returned an empty projection after an inline
15-second literal, which is now the named `pollWaitLimit`.

## Second-round scan

The Go source scan covered 34 packages and 132 direct module edges shared by
macOS arm64, Linux amd64 and Windows amd64. Go compilation rejects package
cycles. The architecture import test rejects dependency edges outside the
recorded owner boundaries. The fourth-round scan below checks both value and
type imports in the SDK and browser applications.

A single line reader for Frame, MCP and Runner was considered during the
transport review. Frame's process peer admits a smaller negotiated ceiling
before a terminator arrives. The Runner control reply passes its buffered
reader to the attached byte stream. MCP admits one strict JSON-RPC object
before SDK decoding. Revisit reuse when another adapter needs an existing
framing contract.

The authentication and observability review traced Realm credentials to
the original Browser Bridge session, mTLS credentials to Remote target
admission and publisher verification to the distribution Store. The
workbench and developer command continue to read execution and settlement
evidence through the existing retirement view.

## Third-round scan

The active Go graph still has 34 packages and 132 direct module edges on the
three supported build targets checked earlier. The changes concentrate on
behavior within existing owners and use the current import checks.

| Boundary reviewed | Verified ownership |
| --- | --- |
| Host graph construction and restoration | Declaration planning selects providers and records reads. The exact binding validates frozen edges and supplies preparation order. |
| SQLite installation ledger | The original transaction validates and advances each settlement. Stored states, recovery and compaction retain their existing evidence. |
| Browser protocol and SDK | The Go control problem defines whether its response establishes refusal. The generator supplies the browser SDK with that fact. The Realm still owns pending work and revalidation. |
| Document workbench and native author | The enabled file setup owns the original source root. Reference capture, exact revision reads and the project scaffold share the bounded reader. |
| OS authority and release diagnostics | Platform rules acquire the original authority. Its database owner drains operations and closes the handle. Publication and process exit keep their own owners and diagnostics. |

## Fourth-round scan

The Go graph contains 34 packages and 133 direct module edges on macOS arm64,
Linux amd64 and Windows amd64. The single new edge connects the Runner to
the complete-input limit. A source AST scan covered 57 SDK and browser
application files and 196 local TypeScript or JavaScript imports, including
type-only imports. Both cycles through Runtime disappeared. The 11 Python SDK
modules have 25 local import edges and no cycles.

| Boundary reviewed | Verified ownership |
| --- | --- |
| Input, publication and staged executable copies | The bounded transfer owns byte admission. The Runner and the document publisher own staging cleanup and original receipts. |
| Browser author application API and credentials | Shared Realm operations own mounting and client projection. Each Host supplies one exact target. |
| Workbench UI and recovery | PreviewSession presents one snapshot lease. The generated control protocol classifies explicit refusal. The preview plugin owns its theme. |
| Document task identity and data access | Queue admits the task name before lookup. The persisted task definition owns its binding. The state vocabulary supplies the retention query and schema. |
| Browser execution, Use and dependency direction | Runtime composes the resource owners. Execution and Use supply the handles they own. Go and SDK checks enforce their recorded import boundaries. |
| Configuration, diagnostics and release qualification | The SDK manifest supplies the version. Hosts compose credentials and execution settings. Retirement reads owner evidence. The installed consumer suites qualify commands and SDKs from their actual artifacts. |

```mermaid
flowchart TD
  entry["Browser SDK entry"] --> runtime["Runtime"]
  entry -.-> execution["Execution resources"]
  entry -.-> use["Use admission and handle"]
  runtime --> execution
  runtime --> use
  runtime --> publication["Publication"]
  use -.-> execution
  publication -.-> execution
```

Dotted edges in the SDK diagram are type imports or re-exports.

## Fifth-round scan

The three checked Go targets still have the same 34 packages and 133 direct
module edges. Scanning the 57 SDK and browser application sources found 196
local edges and zero type or runtime cycles. The 11 Python SDK modules have
25 local edges and zero cycles.

| Boundary reviewed | Verified ownership |
| --- | --- |
| Archive admission and cached files | The path inventory admits entry names. Bounded I/O admits bytes. A capture measures the opened artifact, and the Store advances publication and lease state. |
| MCP grants and supervision | One binding owns connection, the terminal observer and close. Each profile owns the proof of its approved capabilities. Stdio and HTTPS supply their admitted transports. |
| Workbench credentials and UI | The Go API admits the bearer credential. The generated failure provides its code. The preview connection owns the original opening, and rendering and release observe that state. |
| Configuration and diagnostics | The module and SDK manifests still supply release inputs. The workbench retains decoded application failures and the underlying cause of an unobserved reply. |
| Installed Go consumers and CI | The independent consumer owns qualification and exposes the requested proxy after verification. CI exercises failed installation after building its candidate archive. |
| Durable storage and execution | SQLite owns durable grants and settlement. The original Host, Runner, Realm and guest runtime each own their live execution and exit evidence. |

## Sixth-round scan

The source scan found the same 34 Go packages and 133 direct module edges
across macOS arm64, Linux amd64 and Windows amd64. The 57 SDK and browser
application sources have 196 local import edges and zero type or runtime
cycles. The 11 Python SDK modules have 25 local edges and zero cycles.

| Boundary reviewed | Verified ownership |
| --- | --- |
| Development state and workflow | The directory creation claims one session. Process author state stays within the project. The installed tools retain their original reload and shutdown operations. |
| Archive evidence, trust and cache | Archive admission owns portable paths and compressed input limits. The manifest owns artifact facts. The Store owns publisher approval and sealed physical storage. |
| Browser Use and durable settlement | The durable proof keeps its identity. The Bridge observes the original exit and stops admitting descendants. Host Use owns completion of its resource and approval. |
| Host catalog, native and browser consumers | The catalog owns publications and revisions. A snapshot presents captured facts to both consumers. An exact plan admits a selection and a Use protects its real implementations. |
| API, UI and SDK tooling | HTTP operations and their generated projections supply the application protocol. The Runtime owns authenticated control and the workbench presents its observation. Build and package checks exercise those same declarations. |

## Seventh-round scan

The source graph has 34 Go packages and 134 direct internal imports on each
of macOS arm64, Linux amd64 and Windows amd64, with zero cycles. The one new
edge connects `framedev` to the bounded I/O package already used by Runner.
The 57 SDK and browser application sources still have 196 local imports
including type edges. The 11 Python SDK modules have 25 local imports. Both
graphs remain acyclic.

| Boundary reviewed | Owner and verification |
| --- | --- |
| Host contracts, selection and permissions | The Host admits one exact declaration per nominal key. Its optional Go binding is local to that Host. Conflicting batches leave the registry intact, and metadata and Events use the captured declaration. |
| Durable submissions, recovery and compaction | SQLite owns sequence continuity, request integrity and the synchronized prefix. The pending view exposes rows after validation. The original receipt remains readable until authorized compaction. |
| Development state, event output and queries | The reload operation owns completion. Admission reads its recorded result. The terminal event writer owns delivery order and shutdown joins it. A held writer exercises the interval between these facts. |
| Control protocols and diagnostics | Runner owns its typed messages, deadlines and capacity error. The development Realm shares whole-line admission with Runner. The process peer owns its negotiated chunk limit and MCP owns JSON-RPC framing. |
| Application UI, SDKs, configuration and CI | The application retains its bearer policy, generated API and workbench view. The SDK entry points and manifests still define consumption and release. Packed and installed consumers exercise each boundary. |

The queue below records the five migrations. The final review found no
additional shared mechanism among the transport readers that would preserve
their different admission and handoff contracts.

## Eighth-round scan

The [source graph](architecture-imports.md) covers 34 Go packages with 134
internal edges, 118 JavaScript and TypeScript files with 323 edges, and 22
Python files with 42 edges. The three Go platform graphs have identical
edges. All these graphs are acyclic and agree with the previous candidate.
Within the wider scan, the non-test SDK and example JavaScript and TypeScript
sources account for 68 files and 201 edges, and the installed Python SDK
sources account for 11 modules and 25 edges.

| Boundary reviewed | Owner and disposition |
| --- | --- |
| Content storage, leases and collection | The original Store counts admitted I/O and leases. Its final claim releases the directory. Its successful public-to-private rename identifies the tree that cleanup can delete. Retention still belongs to the application. |
| Runner API, configuration and failure handling | The client admits the entire control before asking the configured daemon to start. The Runner owns the actual process and its exit. A refused launch returns the original nondispatch evidence. |
| Browser authorization, routes and UI | The Bridge owns the live Use and immutable grant. Routes refer to it. Receipts can reproduce a grant while the Host still decides whether it can be used. The workbench and React adapter consume the authorized projection. |
| Portable data and generated contracts | The value package owns exact-number decoding. Each published descriptor owns its generated projection. Numeric input, round trips and generated artifacts exercise those boundaries. |
| Durable state and recovery | SQLite owns admission to the release transaction, the original approval and its first proof. Host close and delegated Realm recovery enter with different evidence. An observer can replay the stored result. |
| Diagnostics, policy and delivery | The development commands own their event order and exit diagnostics. The application supplies bearer policy, trust and runtime targets. The installed SDKs and independent author projects exercise these contracts outside the checkout. |

The six decisions close the duplicate implementations identified in this
round. The review also traced the remaining browser wire copies. Local plans
contain nested slices and pointers, and snapshots contain independently
mutable candidate lists. Their public boundaries still need to detach the
captured data. When a caller presents a grant for authorization, the Bridge
compares its complete wire representation with the original grant.

## Ninth-round scan

The import map at `bf1e0e3` covers 34 Go packages and 134 internal edges on
each of macOS arm64, Linux amd64 and Windows amd64. The JavaScript and
TypeScript graph has 119 sources and 325 edges. The Python graph has 22
sources and 42 edges. All three graphs are acyclic. Only the shared callback
test fixture and its two consumers changed the recorded edges.

| Area | Ownership and outcome |
| --- | --- |
| Domain rules, schemas and public API | The value package admits a typed wire model and uses it for decoding and field projection. The contract and browser generators still emit their checked-in files byte for byte. |
| Binding and catalog state | Resolution freezes external choices, and restoration detaches the business record. Setup and selection can share immutable provider slots. The Host separately rechecks installations, grants and execution membership at admission. |
| Data access, caching and recovery | Admission snapshots the registered readers. Each reader consults the original business record. The SQLite transaction, first release proof and receipt reservation own their respective durable transitions. |
| Authentication, errors and retries | The signer reissues the original browser grant token. Live Realm, lease and Use checks still belong to the Bridge and Host. Repeated control requests can read their settled result independently. |
| Workbench, SDK and diagnostics | The workbench connection owns reconnect, and its session owns the borrowed preview. Lifetime and the control pump apply different policies when observing the same callback failure. Their test matrix now has one owner. The retirement view and development command continue to project original operation evidence. |
| Configuration, package boundaries and tooling | The Go module and SDK manifest select the toolchain and supported runtime. Commands compose concrete drivers and application policy. Generation drift, import rules, packed consumers and native CI exercise those boundaries. |

A duplicate-body scan examined 2,108 production Go functions. The one
identical pair of 100 or more formatted bytes was the public MCP prompt and
resource preparation methods. Both need to return a nil connection interface
when binding fails. HTTPS opens the concrete session, while the common
query admission already lives in `bindQueries`. An extra conversion helper
would move a Go return convention into another layer.

In the final JS/TS tree, 18 of 19 identical function-body groups of at
least 130 characters came from generated contracts. The remaining group is
a reconnect response in two test hosts with different Realm identities.
Python's 217 functions contained no repeated normalized bodies at that
size. These comparisons supplemented the call and state review. The
remaining projections, distinct test hosts and transport adapters have
specific callers and contracts. The scan identified no further high-value
migration at this baseline.

## Tenth-round scan

The round starts at `699876a`. The source map now covers 34 Go packages,
120 JavaScript and TypeScript files and 23 Python files. All 501 internal
edges from the ninth round were reproduced. The two new source files implement
the check itself. The graph and its regeneration command live together in the
[internal import graph](architecture-imports.md).

| Area | Authority and review outcome |
| --- | --- |
| Domain models and API contracts | Each public constructor enforces its own descriptor envelope. The enclosing capability can compile its checked members directly. The dialect owns keyword rules, the Node graph owns schema positions, and the generator owns declaration order. |
| State, storage and caching | Host admission checks current bindings and grants. SQLite owns the first durable release. A cached result or a replayed browser receipt can recover that decision. Cross-version recovery exercised both owners. |
| Identity, errors, retries and diagnostics | The signer reconstructs the original grant token. The Bridge and Host check the live scope. A lost acknowledgement can be replayed from the settled operation. The document CLI reads the stored task, and the retirement view reads the original operation evidence. |
| UI and design system | The document workbench owns its connection and borrowed preview. The browser and image author projects ship independently. Their shared connection is installed when a project is assembled, and each project owns its presentation. Chromium exercised both author projects and the document workbench. |
| Configuration, module boundaries and tools | Go and npm manifests select the toolchains. The build verifies static imports against the map, and independent worktrees now share the linter's existing lock by waiting for their turn. |

The duplicate-body scan covered 2,110 production Go functions, 2,795 JS/TS
functions and 225 Python functions. Go had one pair above the 100-byte
threshold, the MCP prompt and resource adapters that convert a failed binding
to a nil interface. At the 130-character threshold, 18 of the 19 JS/TS groups
were generated. The other group serves two test hosts with different Realm
identities. Python had no matching group. These remaining cases have distinct
owners or are projections of a shared source. The review closed A56–A61.

## Eleventh-round scan

The [source import graph](architecture-imports.md) covers 34 Go packages,
121 JS/TS files and 23 Python files. Its 506 internal edges are acyclic,
including the union of the three supported Go platform graphs. A test fixture
shared by four suites accounts for the new source and five edges.

| Area | Ownership and decision |
| --- | --- |
| Domain and API contracts | Each public Python constructor owns its complete envelope. Node exposes callable methods through the capability that owns the frozen declaration. Each schema owns its reference targets and compiled patterns. |
| State, data access and recovery | The Lifetime's original close decides when cleanup is pending and when release is proven. SQLite persists the first proof and the original business record. A waiting client only needs a snapshot when it returns. |
| Authentication, retries and diagnostics | The signer and live Host grants govern access. The original operation owns replay after a lost acknowledgement. Cross-version readers recovered the same receipts, tasks and release diagnostics. |
| UI and design system | The workbench connection and preview session own separate lifetimes. The application stylesheet frames the workbench, while a plugin ships its preview theme as a resource. Live tests exercised both owners through a Host restart. |
| Configuration, tooling and module boundaries | Runtime versions and entry points remain in their Go, npm and Python manifests. The source checker evaluates every published graph through one cycle rule. Installed consumers qualified the public SDK and command boundaries. |

The duplicate scan found one repeated body among 2,111 production Go functions
at 100 formatted bytes, the two MCP typed preparation adapters. Of the 19 groups
among 2,796 JS/TS functions at 130 characters, 18 came from generated contracts
and one from test hosts with different Realm identities. Python's 232 function
definitions had no duplicate body at that size. The four checked-in portable
service fixtures declare one to four methods. A binary-search trial retained
the same allocation per method handle. A dispatch profile showing material
lookup cost would justify reopening that change. A62–A67 are closed.

## Thirteenth-round scan

The [source import graph](architecture-imports.md) covers 34 Go packages,
120 JS/TS files and 23 Python files. Its 503 internal edges are acyclic.
`internal/boundedio` gained the root package as its only dependency (A77), and
the CLI no longer imports the read mechanism directly.

| Area | Ownership and decision |
| --- | --- |
| Domain and API contracts | Exported Go names each have a caller outside their package or in a downstream consumer. Archive drivers receive each fact once. Optional Host interfaces are asserted where they are implemented. |
| State, data access and recovery | One package owns local authority locks and directory durability. The content Store, Runner and SQLite keep their own admission and recovery decisions. |
| Errors, retries and diagnostics | Invalid input and exhausted capacity have one category each across Go packages. Remote endpoint loss, Runner ownership and SQLite settlement keep their own sentinels because callers retry or recover on them. |
| UI and design system | The converter-update panel renders each diagnostic record through its own function. A differential run kept all 36 lines of a fully populated view. |
| Configuration, tooling and module boundaries | The architecture test now also rejects `Flock` outside `internal/localfile`, `crypto/sha256` outside its two owners, and package-local invalid or capacity categories. A Markdown scan resolved every Go API reference outside the historical migration table. |

The duplicate scan at 60 formatted tokens found three groups among 2,105
production Go functions, all within examples or symmetric `Clone` bodies. At 40
tokens the remaining groups are constant blocks, the three MCP typed preparation
adapters that avoid a typed-nil `Connection`, and the two directory unsealing
walks. One of those walks was test-only and moved to the tests. No
handwritten TypeScript function exceeds a complexity of 20.
`deadcode` reported no unreachable function that production code or a library
entry point does not call.

Three candidates were retained after a deletion check. `RealmDriver.RealmBound`
keeps its result because a downstream test host derives it from the profile.
`call` is a 71-line vocabulary that downstream plugins import from nine
files. The public `retirement` package serves both the developer command and the document
workbench.

## Fourteenth-round scan

The [source import graph](architecture-imports.md) is unchanged at 34 Go
packages, 120 JS/TS files and 23 Python files, with 503 acyclic internal edges.

| Area | Ownership and decision |
| --- | --- |
| Domain and API contracts | Every Go type with a closed string vocabulary that reaches a schema publishes it (A78). Handwritten SDK literals are checked against unions in `protocol.generated.ts`, so they project the vocabulary rather than owning it. |
| State and data flow | The local workbenches share one serve-and-drain owner. The developer command keeps its own shutdown order (A79). |
| Errors, retries and diagnostics | The document workbench's refusal codes have one Go owner, and the web client consumes them through the generated contract. |
| Tests, build and tooling | Schema enumerations and CI test selections are checked against their owners (A80). Function complexity has a ceiling in both languages (A81). |

`deadcode` with tests reported no unreachable function. The duplicate scan at
80 tokens found one group: the two examples' independent wrapper-ordering
policies over different metadata types. Before A81, the most complex production
Go functions were the browser Bridge's receipt lookup and the document
converter-update view, both at cognitive complexity 30. Each coordinates a lock
and a store read, and splitting either would scatter one critical section. The
largest handwritten TypeScript function scored 15. A scan for handwritten files
holding a whole Go vocabulary found only tests and SDK code typed against
generated unions. The two example `openDevelopment` functions both implement
the development harness's entry point, so they are not duplicates.

## Fifteenth-round scan

No internal import changed in this round. The
[source import graph](architecture-imports.md) still has 503 acyclic edges.

| Area | Ownership and decision |
| --- | --- |
| Tests, build and tooling | One script owns Chromium verification (A82). Every JavaScript and Python test file is named by a workspace script, a Make target or CI, so no test file goes unrun. Each `go:generate` step that writes TypeScript is followed by Prettier. |
| Configuration and environment | Go, Node and Python each have one declared toolchain floor (A83). Each of the 42 remaining `FRAME_` variables has a writer or is documented. Every flag of every repository script has a caller. |
| UI and design system | The workbench colors have one palette (A84). The plugin's document theme is a separate rendering asset with its own colors. |
| Errors, retries and diagnostics | Every Go error string is lowercase and every formatted cause is wrapped. The two schema refusals share one value (A85). |
| Domain and API contracts | Exported boolean fields describe facts rather than modes. The Runner's cgroup root and Windows Job switch never coexist, because each is refused on the other's platform. |

The Go duplicate scan at 45 tokens found only constant blocks and symmetric
`Clone` bodies. Across test packages, nothing longer than a few lines repeats.
A token-window scan of handwritten TypeScript at 45 tokens found four small
groups. Two of them are the JSON writer and the portable capture, which each
refuse non-plain records and cycles with their own failure prefix while
traversing for different results. The others are the example's own SHA-256
helper, which may not import SDK internals, and three unrelated
close-aggregation and handler-shape checks. Python has none.
Numeric literals outside constants are bases, bit widths, ZIP header layouts
or named limit fields. The two workbench token generators stay for the
reason the thirteenth round recorded.

## Work queue

| ID | Status | Scope and verification |
| --- | --- | --- |
| A01 | Complete | Consolidate Go source import checks and enforce the Runner, persistence and composition boundaries. Check macOS plus the Linux and Windows import graph. |
| A02 | Complete | Migrate archive, local file and application/CLI buffered reads. Cover exact, excess and maximum limits, I/O failure and cancellation. |
| A03 | Complete | Use one connection scope for each SQLite callback and remove its redundant executor field and shutdown guard. |
| A04 | Complete | Use the built SDK for typechecking, workspace tests and packed consumer checks in one verification run. |
| A05 | Complete | Use the installed catalog and persisted owner grants to admit Store reopen. Verify layout changes, exact constraints and unauthorized grant reassignment. |
| A06 | Complete | Let interpreter exit pass through request and stream execution. Use real subprocess exit and late stream failure checks. |
| A07 | Complete | Remove the bridge's dependency on capability publication. Keep literal emission private to the generators and retain the complete projection entry points. |
| A08 | Complete | Admit a complete bounded source before any contract decoder runs. Both descriptor dialects share the portable input limit. |
| A09 | Complete | Separate remote fixture lifetime from per-operation waits and exercise the full remote race suite. |
| A10 | Complete | Remove hostile value inspection and counter saturation from the browser author example. Check ordinary errors, observer failures and long outages. |
| A11 | Complete | Centralize browser replay admission and acquisition handoff. Verify Realm fences, cross-kind conflicts, original receipts and repeated close. |
| A12 | Complete | Delete the workbench's separate snapshot cache and queue. Exercise lost capture, close and acquisition acknowledgements against the real Host. |
| A13 | Complete | Package a single stdio profile and use the canonical size limit. The digest and shapes matched the baseline. Node's installed tarball, Python's installed wheel and both real Go interoperability suites passed. |
| A14 | Complete | Enforce stable import direction for execution, distribution and contract publication in the existing Go architecture test. |
| A15 | Complete | Remove fixture-wide deadlines from Host capacity and document bootstrap. Both packages passed three consecutive race runs. |
| A16 | Complete | Refresh the locked test dependency and verify a clean install and npm audit. |
| A17 | Complete | Delete the custom boolean parser. Both author commands produced one readiness result and confirmed shutdown in one-shot mode. |
| A18 | Complete | Use one exact provider walk for validation, projection and recovery order. Test restored and shared bindings through Host, browser and document admission. |
| A19 | Complete | Remove duplicate installation receipt queries and confirm validated settlements directly. Exercise original receipts, corruption fencing, and recovery. |
| A20 | Complete | Remove the handwritten SDK refusal list. Verify generated controls and browser recovery for refusal and unknown outcomes. |
| A21 | Complete | Remove direct workbench file access and the author's duplicate source reader. The new tests reproduced disabled source access and directory replacement on the baseline. Both cases passed after the migration, with exact revision, cancellation and scaffold checks. |
| A22 | Complete | Delete the platform-specific SQLite release forwarding. Verify original authority and transaction shutdown. |
| A23 | Complete | Migrate executable snapshots and publications to the shared complete-input limit. Verify exact and oversized input, cancellation and fail-closed cleanup. |
| A24 | Complete | Share realm route mounting, input admission, credential check and generated declarations across both browser author commands. Verify rejection before decode and original Realm exit. |
| A25 | Complete | Drop the pending preview snapshot on a definitive refusal. Reproduce the extra close on the baseline and verify recovery still closes an original lease after lost acknowledgement. |
| A26 | Complete | Check the Runner's shared transfer edge, the browser author routes and the operator projection packages. The gate rejects a SQLite import in a Windows-only author file on macOS. |
| A27 | Complete | Validate Queue identity before accessing the source and use one decoder for persisted definitions. Derive retained states from the task vocabulary and test original admission, replacement and reopen. |
| A28 | Complete | Move execution and Use handles to their owners and remove the Runtime back edges. Verify public declarations, browser behavior, collection of released handles and a forbidden type import. |
| A29 | Complete | Stream bounded archive and directory inputs into private staging. Reproduce the old whole-file buffering, verify chunk order and compare the existing publication benchmark. |
| A30 | Complete | Use one session owner for tools, prompts and text resources. Verify stdio and HTTPS, bounded discovery, no implicit refresh and actual session exit. |
| A31 | Complete | Publish only a qualified retained Go candidate. The independent consumer job exercises failed installation, and the managed consumer verified the published proxy. |
| A32 | Complete | Use one artifact capture for archive, byte reads and streaming verification. Verify the affected race suites, exact ZIP output and verified acquisition allocations. |
| A33 | Complete | Carry the decoded application failure into the preview owner. Clear a refused first opening and retain an earlier unknown operation after a refused retry. |
| A34 | Complete | Create each development state directory once. Refuse existing targets and verify process state placement before touching the path. |
| A35 | Complete | Share ZIP entry admission and exact artifact verification. Remove the offline verifier's writable copy and compare the two measured fixtures. |
| A36 | Complete | Remove the live copy of the proof ID and the second retirement path. Keep each confirmed original Use through settlement. |
| A37 | Complete | Give each captured Point one revision and candidate entry. Freeze selection membership and retain only the original identities an exact plan uses. |
| A38 | Complete | Collapse the three Host declaration indexes. Check batch rollback, exact reference lookup, local type admission and metadata capture. |
| A39 | Complete | Audit the complete retained ledger and collect pending settlements on demand. Exercise late corruption, original evidence and the existing crash and compaction suites. |
| A40 | Complete | Admit immediate queries and new reloads once the original reload completes. Reproduce both failures with a held terminal writer and verify event order. |
| A41 | Complete | Drop intermediate JSON buffers from both Runner senders. Check exact request size, closed control variants and byte-identical request and reply fixtures. |
| A42 | Complete | Remove the development Realm's maximum-size allocation and Runner's extra read at the line boundary. Check buffered payload handoff, exact size, EOF and reader failure. |
| A43 | Complete | Release the directory at the final claim. Check admitted I/O, lease handoff, refused removal, cancelled waits and exclusive reopen. |
| A44 | Complete | Admit the complete Runner control before starting its daemon. Reproduce an oversized launch and verify nondispatch and original authority lifetime. |
| A45 | Complete | Retain the original browser grant inside the Bridge, detach caller-owned lists and validate routes against their live Use. Check mutation, replay and exit. |
| A46 | Complete | Reuse the exact-number decoder during shape admission and retain the public numeric-document benchmark. |
| A47 | Complete | Move content retirement behind retention approval. Check the private namespace during a refused removal, an occupied destination, crash recovery and lease protection. |
| A48 | Complete | Give a stored Use one release transition. Check original proof replay, conflicting proof sources, Host absence and recovery of the original Realm in a later epoch. |
| A49 | Complete | Admit the wire type graph once per decode and use its fields for projections. Check custom codecs, pointers, recursive inputs and unchanged destinations on refusal. |
| A50 | Complete | Share frozen bindings through Host catalog selection, preparation and Use acquisition. Check nested mutation isolation, exact provider identity and the two-Point acquisition benchmark. |
| A51 | Complete | Publish one ordered registration per owner batch. Exercise reentrant storage reads, sealed and full registrations, stable IDs and partial read failures. |
| A52 | Complete | Delete the extra watch completion channel. Check the overflow reason before and after draining, the exact buffered revision, copied handles and subscription capacity. |
| A53 | Complete | Remove the mutable input copy from canonical JSON capture. Check caller-owned bytes, exact numeric spellings, invalid documents and identity after re-admission. |
| A54 | Complete | Read settled replay results from their control operation. Check concurrent waits, cancellation, original delivery, durable replay and mutable public projections. |
| A55 | Complete | Migrate both SDK callback suites to one test fixture while retaining their consumer-specific assertions. Compare packed SDKs and rerun both suites. |
| A56 | Complete | Remove repeated nested method admission and check raw and aggregate budgets through both public constructors. |
| A57 | Complete | Replace private full-profile copies with keyword lookup and exercise mutation isolation and the shared dialect corpus. |
| A58 | Complete | Delete the second recursive schema walk and qualify both schema positions and literal data across languages. |
| A59 | Complete | Iterate the resolved declarations from both language emitters. Compare the public CLI outputs and exercise generated consumers. |
| A60 | Complete | Regenerate the dependency map from source, enforce cycles and drift, and verify temporary Go, ESM/type and Python cycles. |
| A61 | Complete | Reproduce cross-worktree lint contention and use the pinned linter’s native lock waiting. |
| A62 | Complete | Remove per-schema validator-class construction and check independent patterns against the shared corpus. |
| A63 | Complete | Enforce the aggregate Python method limit at the public constructor and reuse the capability's bounded capture. |
| A64 | Complete | Eliminate application-value JSON round trips and reuse the measured snapshot for schema work limits. |
| A65 | Complete | Compile Node methods from the capability's frozen member and exercise its supported construction path. |
| A66 | Complete | Stop rebuilding the pending-resource list on each wake and verify both close waits against late proof and cancellation. |
| A67 | Complete | Reject an architectural cycle split across OS-specific source files, including when regenerating the map. |
| A68 | Complete | Give Node capability admission ownership of descriptor bounds and send captured values through the process peer. |
| A69 | Complete | Render JSON artifacts from one publication and pass the requested Go output directly to the generator. |
| A70 | Complete | Apply the [test standards](testing.md) to generated consumers, SDK admission and the document workbench. |
| A71 | Complete | Move the Store, Runner and SQLite locks and directory syncs to `internal/localfile`. Check contention, release, non-regular refusal and the Windows pinned lock file, and cross-vet Windows, Linux and FreeBSD. |
| A72 | Complete | Migrate six streaming hashers to `value.Digester` and check that a temporary `crypto/sha256` import outside its owners fails the architecture test. |
| A73 | Complete | Delete three exports with no outside caller and move the test-only sealed-tree cleanup into tests. |
| A74 | Complete | Replace the distribution and contractgen invalid and capacity sentinels, reduce the CLI classifier to one sentinel per category, and check that a temporary package-local `ErrCapacity` fails the architecture test. |
| A75 | Complete | Pass `ReleaseRef` to archive drivers and delete the unit-ID, profile and verified-entry rechecks. Run the archive install suites for process, MCP HTTP, remote and Wasm. |
| A76 | Complete | Assert `framehost.Durable`, `RealmDriver`, `ExportValidator` and `ArchiveDriver` at their built-in implementations. |
| A77 | Complete | Make `boundedio.ErrTooLarge` a capacity error, delete five translations, and keep cancellation distinct from capacity. |
| A78 | Complete | Publish four Go vocabularies and the document failure code to schemas and generated TypeScript, then check that a misspelled client code fails typechecking. |
| A79 | Complete | Move both workbench serve loops to `workbenchhttp.Serve` and check that an admitted poll still gets its reply after the owner stops. |
| A80 | Complete | Check schema enumerations and CI test selections against their owners, and check that a missing constant, a listed literal and an undefined selected test each fail. |
| A81 | Complete | Cap Go cognitive and TypeScript cyclomatic complexity at their current maxima, and check that a probe above each ceiling fails in every lint scope. |
| A82 | Complete | Move the Chromium development loop into the browser workflow script, call only the script from CI, and run both Chromium development scenarios locally through it. |
| A83 | Complete | Delete the root Node floor and two unused overrides, point four documents at the SDK manifest, and check that npm warns from a workspace's `engines`. |
| A84 | Complete | Replace fourteen workbench color literals with role-named custom properties, and prove byte equivalence after resolving them. |
| A85 | Complete | Return one SQLite schema refusal from both paths and name the Bridge poll wait. |

## Native authoring, child Uses and SDK profiles

The branch `codex/architecture-entropy` starts at the local `52c86f9`.
The dependency map and review inventory above cover the entry points examined.
The separate work already present at `5626cf3` covers archive locks, workbench
presentation, shared HTTP serving and toolchain configuration.

| Commit | Owner after the change | Evidence from the consumer |
| --- | --- | --- |
| `00b422d` | Native `Unit.Setup` and `Driver.Prepare` return the whole export set. The Host checks it once before activation. The staged writes, result merge and second native unit constructor are gone. | `buildcheck -apply` produced identical JSON. An installed CLI scaffold and both independent Go author projects built and ran. |
| `ea85e99` | Only the admitted parent supplies a child Use's lifetime, scope, Realm and execution identity. A root request rejects a bare Use lifetime. | The detached-root regression admitted work on the baseline. The new Host refuses it before setup. Host race tests cover concurrent parent closure and SQLite checks durable parentage. |
| `67bd58b` | A required or optional slot supplies both its declaration and its typed setup read. Authors no longer repeat its name and contract in an independent import call. | Separate `document -command queue`, `run` and `status` processes used the original submission and stored result. |
| `af2810a` | The Go generator writes portable and wire profiles into each consuming SDK. Node builds no longer copy them from staging files. | A clean checkout type-checks after `npm ci`. All 78 compiled files in the packed SDK matched the previous revision byte for byte. |

Dynamic Point publications still have their own operation ID and withdrawal.
The activation callback remains sealed when preparation returns, so a slow
driver can be revalidated before it runs. The browser connection owns its Realm
and its session owns the live borrow. SQLite verifies release against the
original proof on reopen. The Runner proves physical exit. These boundaries
also preserve the existing retry, authorization and diagnostic behavior.
The native and import-policy author examples hash their source, so rebuilding
the migrated examples produces new plugin release identities.

On macOS arm64, `go generate ./...` left generated files clean. `make check`,
`make example`, and `scripts/check-browser-workflows.sh` with Chromium passed,
including all eight workbench scenarios. Both directions of a baseline/candidate
document queue and restart preserved the submission, task definition and full
result. `python3 scripts/go-consumer.py` passed both its default and
`--managed-go` modes. Node 24.22.1 passed `npm run check:pack`.
Linux arm64 ran Host refusal, SQLite recovery, Runner I/O and descendant exit
in a private cgroup v2 subtree. Linux and Windows amd64 packages and the
Runner, distribution and SQLite test binaries cross-compiled. Native Windows
Job and NTFS verification requires the Windows CI jobs.

## Browser preparation and archive exports

The baseline is the integrated `main` at `a36bea9`. The review followed a Point
from release authoring and Host admission through the browser, grant and UI.
It also traced retirement in the Realm, SQLite and process owners.

| Commit | Rule and consumer change | Verification |
| --- | --- | --- |
| `4afff90` | Each prepared object carries its own optional metadata. The SDK emits one entry, and the Host validates all identities before decoding Point values. The parallel contribution list and its object-ID join are gone. | Real Chromium author and document workflows passed. A representative Ready request went from 673 to 431 bytes. Extra Point members appeared in the Host catalog with their own metadata. |
| `bf5c709` | A package author attaches metadata directly to its Point export. The static driver reads the same entry. The manifest-wide registry, lookup and clone are gone. | Old and new CLIs produced byte-identical plain archives. Repacking an old contribution changed the release digest and retained `9007199254740993` through installation and Host selection. Explicit null and omission produced distinct release digests. |
| `cfd7ecf` | A Host plan approves one unit. The Runtime admits its exact imports and binds to the original providers. Module loaders take `(plan, lifetime)`, and `publish` derives the instance from its execution. The in-plan dependency sort and per-execution instance map are gone. | A delayed admission accepted a replacement provider on the baseline. The regression now refuses it before consumer setup. Independent provider and consumer executions still close in dependency order. The generated clients reject each other's old and new plan shapes. |

Host selection owns provider order and authorization. The Realm still needs a
live instance index to bind and protect exact native objects. The instance lifetime covers module cleanup and protects the provider while
its consumers run. The enclosing execution also owns pending Use admissions
and its own close proof. SQLite receipts resolve lost
acknowledgements across restart. The Runner, remote transport and Wasm driver
retain authority over their actual resources. Application logging, retry and UI
state were traced through the document workbench and React binding. They
observe those outcomes and own presentation and retry of their own requests.

The signed manifest contract inventory also remains. A publisher can attest a
service descriptor used by a Point without exporting that service from a unit.
The archive and module verifier each checks bytes entering its own trust boundary.
Browser and process message limits are measured against each transport's envelope.

Flame at `fb76f8e` was checked in a disposable checkout. The package publisher
in `runtime/internal/adapter/integration/pluginpackage/author.go` now needs to
attach metadata as it builds each export. In the web client,
`apps/web/lab/scenarios/compositionTransport.ts` supplies one unit and projects
the object references for grants. The loader in
`apps/web/src/features/plugins/adapters/componentModules.ts` and its
`apps/web/tests/integration/runtime-http/plugins.e2e.test.ts` fixture take the
unit from the plan. The migrated copy passed Web type checking, built the
package CLI and exercised component release packaging. This check accounted
for older Frame source migrations in the pinned Go dependency as well.

On the integrated code at `cfd7ecf`, `go generate ./...` left the checkout
clean. `make check` passed the import map, Go race suite, vet, lint, 470 SDK
tests, npm tarball checks, Python checks and vulnerability scan. `make example`
ran the indexer and the tagged conformance suite. With
`FRAME_CHROME_EXECUTABLE` set, `scripts/check-browser-workflows.sh` passed all
eight document scenarios and both independent author projects in Chromium.
`python3 scripts/go-consumer.test.py` and `python3 scripts/go-consumer.py`
passed, including a separate `--managed-go` run. Node 24.22.1 passed
`npm run check:pack`. Linux arm64 executed the browser admission, Ready and
archive metadata cases. Linux and Windows amd64 cross-built all Go packages.
The Windows jobs on the published baseline passed. Native Windows execution
of these local changes awaits a future push.

## Contract admission, fixed imports and browser handoff

The baseline is `adfd6da` on `main`. The review traced author files, package
manifests, Host planning, persisted bindings, browser control, generators and
the shipped Go, TypeScript and Python consumers.

| Commit | Change of ownership | Evidence |
| --- | --- | --- |
| `6617529` | Published bytes produce a declaration. The Host admits the whole file with one call to `Register`. | The previous author-file reader left its first declaration registered after a conflict. The same Host now accepts the corrected file. |
| `6bd7ffb` | Each Host import owns its optional fixed providers. Packages describe requirements and accepted bindings retain their resolved providers. | The indexer produced the same output. An accepted binding from the baseline parsed and re-encoded to the same 602 bytes, including an optional absence. |
| `f30cf96` | A prepared plan hands its original instance to the browser. The Bridge uses that plan for admission. | Replacing an execution with an identical setup between preparation and acquisition succeeded on the baseline. The new handoff returned `ErrStaleBinding`. A late optional provider also invalidated the original open selection. |
| `ae59fb3` | The method table and message schemas generate the Go and SDK protocol constants. | A changed input or mutation classification changes the identity. Reversing dispatch order preserves it. The generator computes it at build time. |
| `ebb2eba` | The browser plan carries the public configuration, instance ID and source. The Host retains the private digest, and the execution owns its generation. | The smaller wire model changed the generated identity in both peers. Chromium exercised module load, Use, Host restart, publication and independent author reload. |
| `d83b608` | Published native identities use the same canonical declaration as typed Go authors. | The baseline accepted a changed name, version or kind with the original descriptor. An author file with a changed name is now rejected and its original version loads on the same Host. |
| `f8b5d43` | The generator's temporary repository includes the Go output directory. | Both hard-link preservation and symlink refusal run through the actual generator. |

Browser execution and local object IDs have separate consumers. Flame's
composition transport issues different IDs for the two roles. The Realm's
instance index keeps original object lifetimes for local imports. SQLite
retains approved execution and Use receipts across restart. The Runner, remote
and Wasm drivers retain their own exit and resource evidence. Flame's MCP
adapter uses process metadata to map approved exports to its tool endpoints.
The workbench and React binding consume the resulting grants, errors and
receipts for presentation and retry.

Flame at `fb76f8ed9` pins Frame v0.8.1. On a disposable copy with the prior
Frame migrations applied, its package publisher projected `slot.ImportRequirement`
and rejected Host pins before building an archive. Its composition plan omitted
`unit.profile`, `unit.instance.generation` and `unit.instance.configuration`.
The package CLI built, the compiled component release test passed and the Web
application passed its TypeScript checks.

The integrated source at `f8b5d43` passed `make check` and `make example`
on macOS arm64. `go generate ./...` reproduced both protocol constants and
all other generated files. The workbench and both independent author projects
passed `scripts/check-browser-workflows.sh` with `FRAME_CHROME_EXECUTABLE`
set to Chromium. The two SDK revisions accepted their own plan and rejected
the other's shape. The packed SDK passed its consumer checks on Node 24.22.1.

`python3 scripts/go-consumer.test.py`, `python3 scripts/go-consumer.py` and
`python3 scripts/go-consumer.py --managed-go` passed against the committed
candidate. The latter exercised installed Runner cancellation and restart.
Linux arm64 executed the affected Host and browser tests. Windows amd64
cross-built all Go packages. Native Windows execution awaits a branch push.

## MCP dispatch, browser exit identity and dependency upgrades

The branch `codex/architecture-entropy-4` starts at `9c176ed`. The review
followed archive installation, Host admission, the Runner, remote and Wasm
execution, browser control, SQLite recovery, the Go, Node, React and Python
consumers, the workbench, the author tools and the release workflows.

| Commit | Decision and evidence |
| --- | --- |
| `b98149a` | The Python package declares its wheel backend. The consumer builds the wheel through pip's isolated build and installs it offline. The second build environment and its independent tool list are gone. |
| `21eb1f7` | Updated the npm manifests and regenerated the cross-platform lock. Clean installation, packed Node and React consumers, and live Chromium author workflows exercised the new tools. |
| `9c95fbb` | Tools, resources and prompts bind through the same Frame service dispatcher. Standard MCP hosts use `mcp.Tools(mcp.ToolConfig{MaxCatalogPages: 16})`, `mcp.Prompts()` or `mcp.TextResources()` on either transport. The protocol supplies both archive profile names. |
| `0cc7f7e` | Updated the Go module graph, including the MCP SDK fork, Scope, SQLite and its C runtime. Real stdio, HTTPS, Host admission and SQLite tests also passed with the previous Frame implementation and the new modules. |
| `ffafd00` | Updated the Go linter, vulnerability scanner and GitHub setup actions. The candidate passed both pinned Go tools and workflow validation. |
| `379955d` | The original Lifetime's `closeId` identifies evidence, retries, SQLite receipts and acknowledgements. On the baseline, a second Use on the same execution could borrow the first close ID and still be released. The Bridge now reports a conflict and the second Use keeps its protection. |
| `2e0f62e` | CI runs Node 26 and Python 3.15. Consumer tests also install the actual SDKs at the minimum versions read from their own manifests. |
| `dc817d9` | `frame.Implement` enforces unary admission for both typed and wire handlers. A streaming capability previously acquired a service with no streaming entry point. The common check also removed two profile-specific checks. |

The Runner still proves child exit. MCP catalog discovery verifies the
approved tool schemas and read-only hints. The authenticated HTTPS transport
retains its response and redirect limits. The process wire separately verifies
stream chunks, and Wasm checks byte capacity before parsing guest input.
Archive Point metadata describes a particular release. The static driver can
publish it directly. Browser Points report the metadata from actual setup, and
Flame's custom process protocol also carries private physical tool mappings.
These inputs have different producers and consumption times.

Browser control peers echo `closeId` in a durable acknowledgement. Drain
unacknowledged proofs with their original Runtime before upgrading the Host and
SDK together. A database created on `9c176ed` was reopened on the candidate.
Its original Use and execution receipts retained identical bytes and both
releases remained settled. The Runner's own receipt and SQLite's generic
evidence key continue to serve execution owners with other identity formats.
Flame at `fb76f8ed92` needs the old `proofId` echo removed from
`apps/web/lab/scenarios/compositionTransport.ts`. With the cumulative migration
applied to a disposable copy, its Web typecheck, package CLI build and compiled
component release test passed.

On 2026-12-03, the registries reported the current versions for all 15 direct
npm packages and all 30 requirements in `go.mod` (eight direct). The installed
npm tree had no update allowed by a parent's declared range. Vite 8.4.1
requires Rolldown `~1.3.4`, Vitest 5.1.2 pins why-is-node-running to `3.2.1`,
and PostCSS requires Nano ID `^3.3.20`. The other constrained packages come
from Rolldown's paired compiler types and binaries, Happy DOM, Vitest's module
lexer and the Node type declarations. Upstream-only Go requirements reported
by `go list -m -u all` belong to dependency tests, tools or unused modules.
Python's runtime validator is jsonschema 4.26.0 and its build backend is
setuptools 84.2.1. The versions installed in the wheel consumer matched
PyPI's latest releases, including its transitive dependencies.
[Vite package metadata](https://registry.npmjs.org/vite/8.4.1) · [Python validator releases](https://pypi.org/project/jsonschema/).

The integrated source at `dc817d9` passed `go generate ./...` with a clean
tree, `make check`, `make example`, `npm audit`, `go mod verify` and
`actionlint`. On macOS arm64 the suite covered 34 Go packages, 470 Vitest
checks and 31 Python tests. `scripts/check-browser-workflows.sh` exercised
eight document recovery scenarios and both independent author projects in
Chromium. The packed SDK passed on Node 24.22.1 as well as 26.14.0, and the
wheel passed on Python 3.12.16 and 3.15.2.

`python3 scripts/go-consumer.test.py`, `python3 scripts/go-consumer.py` and
`python3 scripts/go-consumer.py --managed-go` passed from the committed
candidate. Linux arm64 executed the browser settlement, SQLite evidence and
managed stdio and HTTPS tests. All Go packages and the affected test binaries
cross-built for Windows amd64. Native Windows results for this branch require a
remote run.

## Durable exit evidence, stdio types and installed dependency resolution

The verified starting revision was `f263993` on remote `main`. The review
followed the existing module and entry-point inventory through Host admission,
storage recovery, the local and remote process profiles, SDK authoring, the
browser workbench, package installation, and CI.

| Commit | Owner and consumer change |
| --- | --- |
| `c5c3b29` | SQLite stores one optional proof per Use. Individual reads, dependency protection and restart recovery all consume that proof. The writable state column and its index are gone. |
| `533b79c` | Each stdio message is registered by its concrete Go type. The hello fingerprint now covers the complete nested schema, its member projections and the wire vocabulary. Go profile readers use `profile.Shapes["request"]`. |
| `da09d0c` | Both the process source and Runner use `runner.CommandSpec`. The driver captures the selected buffers and metadata when the source returns. The Host still supplies the configuration digest and the source still supplies the credential revision. |
| `10e98f0` | An attempt stores its original exit proof and a final acknowledgement bit. Recovery derives approved, handoff and released from these facts. Confirming handoff writes only the acknowledgement. |
| `203d1a9` | npm resolves the tarball in the consumer's own directory. The minimal and full installs reuse that lock. The package check no longer reconstructs a dependency tree from the development workspace. |
| `d3bcbb5` | The selected Go graph includes the current versions of upstream test and tool dependencies. `go list -m -u all` reported no updates across 70 external modules. |
| `0c7c319` | Five parent-scoped npm overrides update the development tools and their transitive packages. All 124 external entries in the lock matched the registry's latest versions, including platform-specific native packages. |
| `4a34fc0` | The SQLite package tests run both offline SQL conversions, verify the original proof bytes and refuse inconsistent releases before changing the old layout. |
| `a1b7846` | Recorded the migration instructions, wire identity, dependency selections and independent consumer checks. |
| `6aee037` | Node validates the same private payload it measured and returns it to the caller. The SDK removed a whole-payload JSON write, parse and prototype traversal from each method admission. |

An old Host at `f263993` created a disposable database containing approved,
handoff and released attempts, an outstanding Use, a settled Use, and a
subordinate receipt. Both offline conversions preserved the request digests and proof bytes. Reopening with the same business
owner configuration retained the original dependency and acknowledgement
obligations. Each inconsistent sample rolled back its conversion. The
committed replay runs with `go test ./sqlite -run TestOfflineProtectionMigrations`.
[Offline migration instructions](../sdk/go/sqlite/README.md#migrate-execution-protection).

The previous stdio fingerprint collided for a map of strings and a map of
arrays with identical member names. Go, Node and an installed Python wheel
each refused the previous handshake and then accepted the new one over the
same connection. Upgrade both ends together. A source-buffer reuse test
reproduced a failed launch before capture. After capture the selected command
started, and the old and new Runner encoded identical control bytes and journal
digests for a request with an explicit credential revision.

The development workspace and an SDK consumer have independent dependency
graphs. The former package check failed to install a valid tarball when the
workspace selected undici-types 8.14.0 and the consumer's Node declarations
required 8.9.x. The new check verifies both installations from the actual
artifact. Root overrides apply to the workspace. Consumers resolve the
published SDK's own dependency ranges. Six Go requirements explicitly select
current versions on upstream-only graph edges. `go mod tidy -diff` proposes
pruning them, which would restore older selections. Python's five installed
runtime packages and the setuptools build backend matched PyPI. The four
GitHub Actions and the two pinned Go check tools matched their upstream releases.

The large-payload SDK test exceeded its five-second limit twice before the
admission change. The public method then agreed with the previous revision
on all 336 combinations of schema and input, including invalid Unicode, unsafe
integers, exact numeric spellings, omitted members and sparse arrays.
With Node 26.14.0, eleven alternating measurements of 128 messages with
16 KiB bodies lowered median admission time from 44 ms to 3 ms. The vector
timings varied under load. The full SDK suite passed with the original
64-by-3,072 vector input and five-second limit.

Reproduce the integrated checks with `go generate ./...`, `make check`,
`make example` and `scripts/check-browser-workflows.sh` with
`FRAME_CHROME_EXECUTABLE` pointing to Chromium. The package gate also runs
with Node 24.22.1 and the wheel with Python 3.12.16. The latest developer
runtimes were Node 26.14.0 and Python 3.15.2. The committed source consumer
commands are `python3 scripts/go-consumer.test.py`,
`python3 scripts/go-consumer.py` and
`python3 scripts/go-consumer.py --managed-go`.

Linux arm64 exercised the proof conversions, actual child startup and Host
restart, the typed handshake and the browser proof retry. Windows amd64
cross-built all packages and the affected test binaries. A disposable copy of
Flame at `fb76f8ed92`, with the previous public migrations applied, built
the package CLI, passed its compiled-component release test and type-checked
the web workspace with the packed SDK.

## Verification log

- Baseline `go test -race ./...` passed on macOS arm64.
- Baseline `npm run check` passed with Node 24, with 479 SDK tests and both
  independent tarball consumers.
- Baseline `make test-python` passed with 26 wheel tests, real Go/Python
  interoperability and the installed Python plugin reload.
- macOS, Linux and Windows `go list` produced identical direct module edges.
- A01 passed the architecture test under `-race`. A temporary Windows-only
  Runner import of SQLite failed at its import site on macOS.
- A02 reproduced a successful empty read at `math.MaxInt64` before the
  migration. The bounded I/O, local file, distribution, affected command and
  document packages passed the focused race suite after migration.
- A03 passed the SQLite, Host, browser, process and document race suites,
  including escaped rows, overlapping readers and original commit recovery.
  Before A05 changed the storage format, a document job queued by `b2ae8cf`
  completed under the checkpoint with its original binding and submission.
- A04 ran `npm run check` and standalone `npm test`. Each built the SDK once
  and ran 479 SDK tests and both workspace suites. The check also verified
  the independently installed SDK tarball.
- A05 reproduced the old layout refusal and verified acceptance of the same
  catalog with reformatted columns and different seed SQL. Changing a literal
  or moving a table to a different owner refused the Store. A CLI fixture
  verified that refusal of the old format left its epoch and task intact.
- A06 reproduced the swallowed stream interrupt in a real child before the
  fix. The installed wheel then passed 28 tests, including both process-exit
  cases, alongside the Go interoperability and Python reload suites.
- A07 passed the browser, contract publisher, document and generator command
  race suites. The browser dependency closure no longer contains
  `contractgen`, and `go generate ./...` produced byte-identical tracked files.
- A08 reproduced prefix delivery to a custom decoder. Boundary coverage
  exercises an exact-limit source and refusal before decoding oversized input.
- A09 traced the original 10-second Host expiry in the first full race run.
  With cleanup owning the fixture, the remote suite passed three race runs
  with its existing per-operation deadlines.
- A10 passed the browser author workspace's 10 unit tests, typecheck, formatting
  and lint. The workspace exercises observer rejection with native Promises.
- Candidate `make check` passed on macOS arm64, including Go race tests, vet
  and lint, npm workspace and packed SDK checks, Python wheel interoperability,
  and the vulnerability scan.
- `python3 scripts/go-consumer.py` installed the committed candidate's commands
  and passed the independent host and native author suites.
- Linux amd64 and Windows amd64 cross-builds passed. The native Windows and
  Linux-specific lifecycle jobs remain in CI.
- `make example` passed the Go/Node streaming and managed reload exercises.
  The browser workflow script passed against the real Go hosts and Chromium,
  including lost acknowledgement recovery and durable Realm release.

## Final candidate verification

- `go generate ./...` left the committed protocol, descriptor and SDK
  projections byte-identical.
- `make check` passed at `7437cd5` with Go race, vet and lint, 479 SDK tests,
  both installed tarball consumers, 28 Python wheel tests, Go/Python
  interoperability, the managed Python reload and the vulnerability scan.
- The independent module consumer passed on the shipped sources at `0d6ceed`.
  Linux amd64 and Windows amd64 built the same sources.
- A fresh source archive of `0d6ceed` passed `make example` and the full browser
  workflow script with Chromium. Those runs exercised Go/Node duplex calls,
  browser recovery, durable Realm release and authenticated artifact download.
- A temporary store from `b2ae8cf` was refused by the new store format before
  its epoch advanced. The baseline reopened the original task. The candidate
  completed a separate task in a fresh directory.

## Second-round candidate verification

- `make check` passed at `5aaf7a1` on macOS arm64 with Go 1.27.4, Node
  24.22.2 and Python 3.14. It ran Go race, vet and lint, 479 SDK tests,
  the workspace suites, installed SDK consumers, 28 installed wheel tests,
  Go/Python interoperability, the managed Python reload and the Go
  vulnerability scan.
- `go generate ./...` left the committed tree clean. The Node and Python
  projections use the same generated profile. Its protocol digest and
  every message shape matched `9ff8c4a`.
- The live browser and process `framedev -once` commands each produced one
  readiness result and confirmed shutdown.
- `make example` passed the managed Go/Node conversation and standalone
  Node and browser-author reloads. The live Go/browser workflows passed,
  including seven real Chromium scenarios. The independent packed author
  also completed its reload workflow in Chromium.
- The independent Go module consumer installed the commands and verified its
  host and both native author projects from committed `5aaf7a1`.
- Linux amd64 and Windows amd64 cross-builds passed. Their native Runner
  and containment scenarios are covered by the platform CI jobs.
- A task queued by the document command at `9ff8c4a` completed under the
  candidate with the same binding and submission identity. The earlier
  command reopened that Store and read the completed task.
- A clean lockfile install reported zero advisories in `npm audit`. The
  Go vulnerability scan also reported zero findings.

## Third-round candidate verification

- `go generate ./...` left the committed tree clean at `2e0fa34`. The SDK
  refusal list now changes with the Go control problem definitions.
- `make check` passed on macOS arm64 with Go race, vet and lint, 479 SDK
  tests, the workspace suites, both installed tarball consumers, 28 Python
  wheel tests, real Go/Python interoperability and the managed Python reload.
  The Go vulnerability scan and `npm audit` each reported zero findings.
- Both branches opened the same temporary SQLite store. The `6981303`
  document command and the candidate each completed a task queued by the
  other. Both directions preserved the task definition, binding and
  submission identity and returned the same completed result.
- The independent Go module consumer installed committed `2e0fa34` and ran
  the external host and both native author projects. Its managed Go run
  also observed the original execution after recovery across a restart.
- `make example` passed the tagged Go/Node suite, the packed Node reload
  and both independent packed-author development workflows in Chromium.
  The separate browser workflow ran seven real Chromium scenarios,
  including lost proof acknowledgement, Host exit and authenticated publication.
- Linux amd64 and Windows amd64 cross-builds passed. Native execution
  checks for those platforms remain in their CI jobs.

## Fourth-round candidate verification

- `go generate ./...` left committed `3223f45` clean. The author client
  projection groups the two shared operations and retains their HTTP methods,
  paths, request models and response status.
- `make check` passed on macOS arm64 with Go 1.27.4, Node 24.22.2 and Python
  3.14. It ran Go race, vet and lint, 479 SDK tests, both packed SDK consumers,
  28 wheel tests and real Go/Python interoperability and reload. The Go
  vulnerability scan and npm audit both reported zero findings.
- The initial parallel qualification exhausted temporary disk space. The
  Runner return test passed three repeated race runs at `57a4fd2` and six at
  `3223f45`. The complete gate passed after the build and artifact checks
  were serialized.
- The `57a4fd2` and fourth-round document commands both opened the same
  temporary SQLite store. Each completed a task queued by the other and
  preserved the definition, exact binding, submission ID and result.
- `make example` passed the tagged Go/Node suite, the packed Node process
  reload and both packed-author development workflows in Chromium.
  The browser workflow passed all seven workbench scenarios, including
  module download recovery, lost proof acknowledgement and authenticated
  publication download. Its Go-backed DOM suite also observed definitive
  snapshot refusal and replayed a lost acknowledgement with the original ID.
- The independent Go module consumer installed the commands and ran both
  native author projects from committed `3223f45`. The installed `framedev`
  passed the browser and image author loops and a packed Node process reload.
  The managed Go consumer recovered the original execution with the installed
  Runner after restart.
- Linux amd64 and Windows amd64 cross-builds passed. Platform CI covers
  native lifecycle scenarios.

## Fifth-round candidate verification

- `go generate ./...` left committed `2c924f0` clean. The independent Go
  consumer regression also passed before the full check.
- `make check` passed on macOS arm64 with Go 1.27.4, Node 24.22.2 and Python
  3.14. It ran Go race, vet and lint, 479 SDK tests, 25 workbench unit
  tests, both packed SDK consumers and 28 installed Python wheel tests.
  Real Go/Python interoperability and Python reload passed. The Go
  vulnerability scan and npm audit each found zero vulnerabilities.
- `make example` passed real Go/Node interoperability, the packed Node
  reload and both independent packed-author loops in Chromium. The separate
  Go-backed browser suite passed eight workbench scenarios, including initial
  credential refusal, lost proof acknowledgement and authenticated
  publication download.
- Document commands built from `9c004d2` and `2c924f0` each ran a task
  queued by the other in the same temporary SQLite store. The original
  definition, exact binding, submission and completed result matched.
- The independent consumer installed the commands from committed `2c924f0`
  and passed the external Host, both native author projects, two Chromium
  author workflows and packed Node reload. Its managed Go check recovered
  the original execution after restart. The verified local proxy was
  published after qualification and retained its files after a second
  request to the same path was rejected.
- The Linux amd64 and Windows amd64 cross-builds passed. Platform CI covers
  native lifecycle scenarios.
- The public distribution CLI produced identical ZIP bytes, stored receipts
  and inspection JSON for a fixed multi-artifact input. Both ZIPs had SHA-256
  `3bf48a8e073fb9069f06f7792a3f609fee35aef7983fb60acf42a7b92839c351`.

## Sixth-round candidate verification

- `go generate ./...` left committed `5258ea6` clean. The independent
  consumer's failed-installation regression passed.
- `make check` passed on macOS arm64 with Go 1.27.4, Node 24.22.2 and Python
  3.14. It ran Go race, vet and lint, 479 SDK tests, 25 workbench unit
  tests, both packed SDK consumers and 28 installed Python wheel tests.
  Go and Python interoperability and installed Python reload also passed.
  The Go vulnerability scan and npm audit each found zero vulnerabilities.
- The initial local runs hit disk exhaustion and concurrent eviction of the
  shared Go cache. The generation check and full gate passed after capacity
  returned and qualification moved to a task-local Go cache.
- The `9247c90` and `5258ea6` document commands ran each other's queued tasks
  in one temporary SQLite store. The original definitions, bindings,
  submission identities and completed results matched.
- Both CLI builds produced the same package receipt and identical archive
  bytes with SHA-256
  `ca28c88690df7ddef5f25d0da255d5932d30eb3871ca555f2802a30d527f96af`.
  The candidate verified those bytes and returned the original verification
  receipt with a missing temporary directory.
- The Linux amd64 and Windows amd64 cross-builds passed. Platform CI covers
  native lifecycle scenarios.
- The independent managed Go consumer installed the Runner from committed
  `5258ea6` and recovered the original execution after restart.
- `make example` passed from a source archive of the candidate. It exercised
  Go and Node interoperability, the packed process reload and both independent
  author workflows in Chromium. The browser workflow passed eight real
  workbench scenarios against the Go Host.
- The independent development consumer installed the candidate commands and
  passed the external Host, both native author projects, the packed Node
  reload and both Chromium author workflows. Its first browser workflow hit
  the existing 120-second timeout during concurrent qualification. The same
  workflow took 34.4 seconds in the serial rerun with the original test limits.

## Seventh-round candidate verification

- `go generate ./...` left committed `673d753` clean. The independent
  consumer's failed-installation regression passed. On macOS arm64,
  `make check` passed Go race, vet and lint, 479 SDK tests, 25 workbench unit
  tests, the packed SDK consumers, 28 installed Python wheel tests, Go/Python
  interoperability and installed Python reload. Both the Go vulnerability
  scan and npm audit reported zero findings.
- Independent Hosts admitted distinct Go bindings for the same descriptor
  after an earlier conflicting batch was refused. The case passed three
  times with the race detector. The held terminal writer regression reproduced
  both old admission failures. The full unterminated control regression
  reproduced the old extra read. The candidate passes both regressions.
- The `1e98eee` and `673d753` document commands each completed a task queued
  by the other in the same temporary SQLite store. The originating command
  recovered the same task definition, exact binding, submission and result.
- Nine Runner requests and seven replies had identical wire bytes on both
  revisions. Their capture had SHA-256
  `290321c4bb298b6b0d92ad4326aa47f1445a0a60f26c043b557b58748763a871`.
  Both mixed Host/Runner pairs passed original-request cancellation, physical
  child exit and recovery after restart. The independent managed Go consumer
  also installed the candidate Runner and recovered the original execution.
- Linux amd64 and Windows amd64 cross-builds passed. Native lifecycle tests
  for those platforms remain in their CI jobs.
- `make example` and the browser workflow passed from a clean source archive
  of the candidate. Chromium 156 exercised both independent author projects
  and all eight workbench scenarios, including lost-acknowledgment recovery,
  Host termination and authorized large downloads. The independent
  development consumer installed the committed commands and repeated the
  external Host, packed Node reload and both Chromium author workflows.

## Eighth-round candidate verification

- The baseline race suite passed at `a66d701`. At `cd53a96`,
  `go generate ./...` left the worktree clean and the failed-installation
  consumer regression passed. `make check` passed on macOS arm64 with Go
  1.27.4, Node 24.22.2 and Python 3.14.2. It ran the Go race suite, vet,
  lint, 479 SDK tests, 25 workbench unit tests, packed SDK consumers, 28
  installed Python tests, Go/Python interoperability and installed Python
  reload. The Go vulnerability scan and npm audit each reported zero findings.
- The former oversized managed launch attempted to start a missing Runner.
  The former refused collection created a visible private directory while
  retention was deciding. Both baseline observations have regressions.
  The distribution, SQLite and browser packages passed three race runs of
  their full suites during the respective migrations.
- The two revisions each queued a document task that the other ran in the
  same SQLite store. The original command read the same definition, binding,
  submission and completed result. In separate reopened stores, each revision
  replayed the other's Host and Realm Use proofs and refused a replacement
  from the other authority.
- Both mixed Host/Runner pairs completed original cancellation, physical
  child exit and recovery after restart. The independent managed Go consumer
  installed the Runner from `cd53a96` and recovered its original execution.
- Each browser build produced and replayed the other build's exact receipt
  bytes for a populated grant, empty grant, accepted publication and refused
  publication. Each reconstructed the original grant token from the same
  signer. A two-artifact CLI fixture produced identical ZIPs, package
  receipts and cross-verification reports. Its archive SHA-256 was
  `e92a3558ae601bd48be2fe8f06af3b64846f2a5525c6fa4f4d56dbf3c3a0bff4`.
- `make example` and the real browser workflows passed from a clean source
  archive. Chromium 156 completed both independent author projects and all
  eight workbench scenarios. The independent development consumer installed
  the committed commands and repeated the external Host, native author
  projects, packed Node reload and both Chromium author workflows.
- All packages cross-built for Linux amd64 and Windows amd64. The Windows
  Runner, distribution and SQLite test binaries also compiled. Native Linux
  cgroup and Windows process and filesystem execution remain platform CI
  checks.

## Ninth-round candidate verification

The baseline Go race suite passed at `82c63e7`. At code candidate `bf1e0e3`,
`go generate ./...` left a clean checkout and the failed-install consumer
regression passed. On macOS arm64, `make check` passed with Go 1.27.4,
Node 24.22.2 and Python 3.14.2. It ran the Go race suite, vet and lint,
479 SDK tests, 25 workbench tests, installed tarball consumers, 28 installed
Python tests, Go/Python interoperability and Python reload. Go vulnerability
scanning and npm audit each reported zero findings. The packed SDK also
passed its minimum-runtime check on Node 24.22.1.

| Public operation on macOS arm64 | Previous allocations/op | Current allocations/op | Previous bytes/op | Current bytes/op |
| --- | ---: | ---: | ---: | ---: |
| Decode a numeric document | 453 | 372 | 21,039 | 11,414 |
| Decode 32 release digests | 342 | 212 | 26,271 | 9,539 |
| Select and acquire across two Points, four candidates each | 166 | 138 | 27,383 | 21,190 |
| Select and acquire across two Points, 32 candidates each | 340 | 144 | 107,950 | 64,716 |
| Query 32 registered owners with empty records | 1 | 0 | 1,152 | 0 |

The table gives medians of three runs of each workload. The codec and JSON
identity fuzz targets ran 45,258 and 75,958 inputs during their respective
changes. The Host package passed three race runs during the binding and
registration changes. Watch tests passed 25 race runs, and targeted
browser replay tests passed 20. As independent negative controls, temporary
source overlays separately exposed a private Use binding, dropped the watch
close reason and returned a grant before its archive attempt finished.
Each corresponding regression failed on the altered implementation.

- Each revision queued a document task that the other ran from the same
  SQLite state. The original CLI read the exact completed task, including
  the original submission, definition, binding and converted result.
- The two revisions exchanged Host and Realm Use proofs across reopened
  authorities. Each accepted the original proof and refused its replacement.
  Four browser receipt shapes replayed in both directions with identical
  bytes, grants, signer-derived tokens and publication decisions.
- Both Host/Runner version pairings passed the independent managed Go
  fixture. The installed Runner from `bf1e0e3` also completed original child
  shutdown and recovery. The external development consumer installed the
  committed commands and exercised both independent native author projects,
  packed Node reload and both Chromium author workflows.
- The release CLIs produced identical ZIPs, packaging reports and crossed
  verification reports for two artifacts. The archive SHA-256 was
  `d65745a34daf0821955703221b1331d450f623b424692e80de7673c25f8ee008`.
  The SDK fixture migration produced identical 83-entry tarballs, SHA-256
  `17789f316b9e8c2b5ef0037b6eb6f6423ce80e465895e2de39ca77b67ac7dd6d`.
- A clean source archive passed `make example`, Go/Node interoperability
  and the live browser workflows. Chromium 156 passed all eight workbench
  scenarios, including recovery after Host termination and lost proof
  acknowledgement. All packages cross-built for Linux and Windows amd64.
  The Windows Runner, distribution and SQLite tests also cross-compiled.
  Native Linux cgroup and Windows process and filesystem behavior require
  their respective platform CI jobs.

## Tenth-round candidate verification

The baseline Go race suite passed at `699876a`. At code candidate `7e36e08`,
`go generate ./...` reproduced the committed outputs. Removing the aggregate
budget check or sharing the published keyword map in temporary source overlays
made the corresponding regressions fail. A separate comparison against the
old binary exposed a change in which error an invalid descriptor returned.
The corrected constructors match the original error categories at both entry points.

`make check` passed on macOS arm64 with Go 1.27.4, Node 24.22.2 and Python
3.14.2. It ran the import check, Go race tests, vet, lint, 481 SDK tests,
10 browser author tests, 25 document workbench tests, packed SDK consumers,
28 installed Python tests and the live Python plugin reload. Go vulnerability
scanning and the separate npm audit each reported zero findings.

| Public Go capability construction | Previous allocations/op | Current allocations/op | Previous bytes/op | Current bytes/op |
| --- | ---: | ---: | ---: | ---: |
| One method | 921 | 834 | 64,941 | 50,665 |
| Sixteen methods | 13,842 | 12,431 | 999,388 | 765,090 |

These are medians of three 350 ms samples per workload on macOS arm64.
Each call to `frame.NewCapability` admitted queries with a required integer
revision in the input and a string output.

- The two CLIs produced 36 identical files from six contract inputs. Separate
  installations of the old and new SDKs agreed on admission, identity and
  value results for 82 schemas and 352 inputs. The candidate SDK tarball
  also passed the minimal and full consumer checks on Node 24.22.1.
- Each document CLI ran a task queued by the other and recovered the same
  completed record. Both directions replayed four browser receipt shapes
  byte for byte. Reopened SQLite stores retained the original Host and Realm
  release proofs and rejected conflicting replacements.
- An external Go consumer installed the committed commands and exercised
  managed child shutdown and original recovery. The development consumer
  exercised packed Node reload and both independent author projects in Chromium.
- A clean source archive passed `make example` and all eight Chromium
  workbench scenarios. One earlier author workflow exceeded its 120-second
  timeout during concurrent builds. It passed at the original timeout on
  retry and in the final archive. All packages cross-built for Linux and
  Windows amd64. The Windows Runner, distribution and SQLite test binaries
  also compiled. Execution against native Linux cgroups and Windows process
  and NTFS primitives awaits the corresponding platform CI jobs.

## Eleventh-round candidate verification

The baseline at `7947b46` passed the Go race and built JS suites. The six
implementation batches end at `e16a7b5`. The additional release-proof
regression at `d7b7461` rejects a temporary mutation that returned pending
settlement from `WaitReleased`. The relevant tests passed 15 race runs.

On macOS arm64, `go generate ./...` reproduced the committed outputs and
`make check` passed with Go 1.27.4, Node 24.22.2 and Python 3.14.2. The gate
ran the import check, Go race tests, vet and lint, 481 SDK tests, 10 browser
author tests, 25 workbench tests and the packed SDK consumers. The installed
Python wheel passed 31 tests, Go Host interoperability and process reload on
both Python 3.12.16 and 3.14.2. Go vulnerability scanning and a separate npm
audit reported zero findings.

| Go Lifetime dependency chain | Previous bytes/op | Current bytes/op |
| --- | ---: | ---: |
| 256 resources | 286,355 | 132,975 |
| 1,024 resources | 2,554,887 | 540,274 |
| 4,096 resources | 29,273,819 | 2,187,706 |

The figures are medians of three 250 ms samples from the repository's
`BenchmarkLifetimeDependencyChain` on macOS arm64. In separately installed
Python wheels, building a 16-method capability used to create 32 validator
classes. The new wheel created one at import and zero during construction.
Admitting 16 input/output pairs reduced internal JSON text decodes from 32 to zero.

- Old and new Python wheels agreed on the shared schema corpus and 500 seeded
  nested values in both value and descriptor mode. The public standalone method
  now refuses a descriptor exceeding its advertised byte limit. The exact
  boundary and an oversized combination of individually valid schemas are tested.
- The installed Node tarballs had the same public entry exports and 83 files.
  Only the internal Node contract JavaScript and declaration changed. The two
  SDKs agreed on 82 schemas and 352 inputs, including exact contract identities.
  Node 24.22.1 passed the minimal and full packed consumer checks.
- The two public CLIs emitted 36 identical files from six contract inputs.
  Document tasks, four browser receipt shapes and SQLite Host and Realm Use
  release proofs crossed revisions in both directions. External Go hosts
  exercised the installed Runner, original exit recovery and both author projects.
- A clean source archive passed `make example` and all eight Chromium
  workbench scenarios. Linux and Windows amd64 cross-builds passed, including
  the Windows Runner, distribution and SQLite test binaries. Native Linux
  cgroup and Windows process and NTFS execution await their platform CI jobs.

## Twelfth-round decisions and verification

- Capability bounds the whole descriptor before compiling method schemas.
  Outbound calls and chunks reach the private peer after method admission.
  Removing repeated capture keeps the original frame, cancellation and capacity
  checks at their owners. The two Node SDK revisions agreed on 82 schemas,
  352 value outcomes and the admitted method and capability identities.
- Contract generation selects each JSON value and encodes it at publication.
  Both CLIs produced 36 byte-identical artifacts from six descriptors.
  Compiled consumers now cover numeric unions, escaped fields and streaming
  metadata. Narrowing the numeric type to JavaScript `number` in a temporary
  copy broke the consumer that assigns a wide integer.
- The Runtime exercises fencing with two live scopes. Removing either identity
  comparison in isolation closed the wrong execution and failed its live call.
  Chromium checks that release after an initial credential refusal sends no
  Realm request. The real Host restart workflow checks retry of the original
  release after credential rotation.
- Relative to `c913b14`, implementation fell by 39 lines and tests by 643.
  Generation left the tree clean. On macOS arm64, `make check`, `make example`,
  the external Go consumer and all eight real Chromium scenarios passed.
  The large-payload SDK test exceeded its five-second deadline under concurrent
  compiler load on both revisions. It passed at the original deadline in
  isolation and in the final candidate gate.

## Thirteenth-round decisions and verification

- A71–A77 remove four parallel lock implementations, six hash-and-convert
  sequences, three consumerless exports, three duplicate error categories,
  five capacity translations and the impossible archive driver checks. Each
  removed duplication now has an architecture rule or a compile-time assertion
  where a regression would otherwise pass silently.
- Relative to `52c86f9`, implementation fell by 45 lines and tests grew by 154,
  mostly lock contention and Digester coverage at their new owner. Generation
  left the tree clean. On macOS arm64 the full Go race suite, vet, the pinned
  linter, the import map check, `npm run check`, `make example`, the external
  Go consumer and all eight real Chromium scenarios passed. Windows, Linux and
  FreeBSD were checked by cross-compiled vet, not by running their tests.
- The Python SDK and every file it reads were unchanged in this round, so the
  wheel check was not rerun.

## Fourteenth-round decisions and verification

- A78–A81 move five closed vocabularies to the generated contract and two
  workbench serve loops to one owner. They also check every schema enumeration
  and CI test selection against its owner and cap function complexity in Go
  and TypeScript. Before each change was kept, a temporary violation proved it
  catches a regression: a misspelled client failure code, an abrupt close
  instead of a drain, a missing enum constant, a listed literal, an undefined
  selected test, and a function one point above each complexity ceiling.
- Relative to `e3af1de`, implementation grew by 33 lines, most of it the
  enumeration methods and the `FailureCode` constants that replace inline
  strings. The workbench callers lost 27 lines to an owner of 20. Tests grew by
  159 lines, mostly the architecture checks, and generated TypeScript by 45.
  Generation left the tree clean, and the import graph is unchanged. On macOS
  arm64 the full Go race suite, vet, the pinned linter, the import map check,
  `npm run check`, `make example`, the external Go consumer and the real
  Chromium workflows all passed. Windows, Linux and FreeBSD were checked by
  cross-compiled vet only; their tests were not run.
- The Python SDK and every file it reads were unchanged in this round, so the
  wheel check was not rerun.

## Fifteenth-round decisions and verification

- A82–A85 give the Chromium verification set, the Node floor, the workbench
  palette and the SQLite schema refusal one owner each, and delete two unused
  environment overrides. None of them adds a machine check, because each now
  has a single declaration with no copy left to drift. The browser entry point
  is one CI line, and the Node floor is one manifest field, which the
  packed-consumer job reads.
- Relative to `77ae377`, implementation grew by 8 lines, the stylesheet by 14
  for its palette, and build configuration fell by 8. Generation left the tree
  clean, and the import graph is unchanged. On macOS arm64 the full Go race
  suite, vet, the pinned linter, the import map check, `npm run check`,
  `make example`, the external Go consumer and the browser workflow script with
  Chromium all passed. The script ran 18 tests, including both Chromium
  development scenarios that earlier local runs had skipped. Windows, Linux and
  FreeBSD were checked by cross-compiled vet only.
- The Python SDK and every file it reads were unchanged in this round, so the
  wheel check was not rerun.

## Sixteenth-round decisions and verification

The starting checkout was clean at `740899bf8eaaa2e31ea34b9265437bf7251e90f6`.
The owner requested direct local commits on `main` in the existing worktree.

| Commit | Decision | Evidence |
| --- | --- | --- |
| `2218871` | Unit imports and exports declare their own archive references. `additionalContracts` carries independently attested contracts absent from every unit. A release rejects conflicting definitions of a nominal contract. | Packaged, inspected and verified an archive. CLI tests also cover signature verification. Manifest tests cover agreement across units, conflicts and redundant attestations. |
| `05a157b` | All three Host activation entry points return their prepared `BindingPlan`. The caller passes it to `Acquire` and uses `Snapshot()` for storage. The separate immediate resolver and caller-side replanning are gone. | Native and process consumers exercised activation and borrowing. The Buildcheck CLI compiled input, emitted a diagnostic and applied a patch. |
| `f5c5892` | The installed `@frame/sdk/browser/author` owns the author connection, query lifetime and failures. Project staging copies the project's sources, build scripts and Realm tools. A single generated operation prepares the HTTP request and decodes its reply. | Independently staged document and image projects loaded the tarball in Chromium. Editing an author's client exercised real reload. The packed consumer imported the new subpath. |
| `59a46d2` | Graph preparation retains its declaration through the last root and final handoff. Earlier completion of one root can no longer discard its candidate reads. | A deterministic public-API test reproduced a successful stale acquisition before the fix. Both direct acquisition and explicit activation now refuse the changed candidate set. |
| `2200ec7` | The original runner attempt holds its terminal observation once. Only its durability can advance on retry. The second map of observations was removed. | A real child exited during a forced journal failure. Inspection withheld its proof, premature acknowledgement failed, and recovery and restart retained the original proof ID. Non-creation and capacity refusals use the same boundary. |
| `8d4258b` | Browser author activation returns the approved root's execution ID and generation. The caller passes that identity to its query. Module loading no longer selects an execution by unit name. | Repeated activation returned the same execution in the live workflow. Incomplete replies, a different Realm and a sealed Realm could not supply that execution. |

The module and import inventories were checked against the public commands,
generated files, package exports, standalone installers and browser workflows.
The kernel and `call` own lifetime and invocation identity. The value model and
Go wire declarations feed the language generators and the shared Node/Python
corpus. Remote TLS, MCP and Wasm each admit a different transport or execution
boundary. Host activation verifies the caller's Realm against the plan before
starting work. SQLite records exit proof and runner acknowledgement separately
because a crash can occur between them. Retirement diagnostics, the React binding and
the workbench observe those owners. The document application owns typed errors
and rotating credentials. The author connection handles plain-text errors and
seals its Realm on shutdown. Both now use the operation's generated
success contract. The sweep also covered limits, retry identity, diagnostics,
authentication and build inputs.

**Upgrade impact.** Replace an archive's old `contracts` list with the unit
references and any additional attestations, rebuild, update digest pins and
obtain signatures or approvals for the new bytes. The adjacent Flame checkout
pins Frame v0.8.1. Its `runtime/internal/adapter/integration/pluginpackage/author.go`
still appends the complete list to `manifest.Contracts`; migrate that author on
upgrade. The runner retains its journal and receipt formats. Host and browser
call examples are in the [unreleased changelog](../CHANGELOG.md#unreleased).

**Verification.** The following passed on macOS arm64 with `GOWORK=off`.

- `go generate ./...` left the checkout clean. `make check` passed the import
  graph check, Go race suite, vet, lint, SDK checks and installed Python
  interoperability. `govulncheck` reported no vulnerabilities.
- `make example` and `make build` exercised the document indexer, Node author
  reloads, cross-language peers and the three Go commands.
- `FRAME_CHROME_EXECUTABLE="/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" ./scripts/check-browser-workflows.sh`
  exercised real preview, proof loss and recovery, and both standalone browser
  author projects. The browser was Chromium 158.
- `python3 scripts/go-consumer.test.py`, `python3 scripts/go-consumer.py` and
  `python3 scripts/go-consumer.py --managed-go` verified the committed module,
  installed CLI, scaffold, runner process I/O and original exit recovery.
- `npm run check:pack` also passed on the declared Node floor, 24.22.1.
  `python3 scripts/check-python-sdk.py` passed on Python 3.12.16 in addition
  to the main check on 3.14.2.
- `CGO_ENABLED=0 GOARCH=amd64 GOOS=linux go build ./...` and the same command
  with `GOOS=windows` passed. Native Windows Job Object/NTFS and Linux cgroup
  execution require the corresponding CI hosts.

## Seventeenth-round decisions and verification

Work began in the clean `/Users/tangerg/Desktop/frame` worktree on local
`main` at `f70fba04215bb9bbc3cffcccc1e2fe50d164c184`.

| Commits | Decision | Verification at the consumer |
| --- | --- | --- |
| `e9526b2`, `85c922c`, `032f0fb` | Distribution captures one canonical release for the development Host and the archive CLI. The private author declaration, its generated types and its separate hash were removed. The author adapter depends directly on distribution. | Packaged and verified the four-unit document plugin. Whitespace in its source manifest cannot change its release. A metadata-only package now also preserves a pre-existing cancellation and its cause. |
| `9a25421` | A browser Bridge gets the Realm from the credential and checks that the installed root uses this Bridge before dispatch. The caller receives the exact activated execution. | A second authenticated window received its own preparation. Invalid credentials, a sealed Realm and a native root were refused before setup. |
| `719d435`, `644bb09` | Go stdio selects the published message variant from bounded member names and decodes into the same types used to write the wire. The flattened envelope and its field map were deleted. | Ran the Go/Node duplex and cancellation exercise and the installed Python peer. Mixed shapes and duplicate fields are rejected. A present null result remains a result. |
| `1c371ec` | Each execution approval stores its original source and its reachable unit bindings. `Attempt.Binding()` supplies the rooted graph. | Converted an isolated SQLite copy twice and reopened it. Conflicting roots rolled back the transaction. A previously recorded exit and its acknowledgement could still settle the original request. |
| `407a2f6` | Node authors pass their definition directly to `serve`. It captures the setup receiver and all import cardinalities for the handshake and actual binding. | Ran the document indexer and reloaded a standalone Node plugin through the installed SDK. |
| `1f66ecd` | The original proof addresses the attempt and Realm. SQLite stores the proof and runner acknowledgement. `AttemptRecord.State()` derives the state presented by retirement diagnostics. | Recovered a child exit across Host and Runner restarts. A foreign proof could neither settle an existing approval nor conclude that an unknown approval was absent. |
| `b04608f` | Browser `defineUnit` captures each slot's contract and optionality once. The build script and the runtime both read those frozen slots. | Installed, queried and replaced independent document and image plugins in Chromium. |

The final inventory covered the kernel and value contracts, Host planning,
package admission, SQLite protection, process and browser execution, remote,
MCP and Wasm adapters, all SDK entry points, the React and workbench consumers,
generated contracts and command-line tools. The import graph checks Go on
three platforms. Package exports, fixtures, generators and dynamic entries
were searched for the retired APIs and source files.

An installation's fixed providers constrain later caller selection. Removing
that constraint would allow a caller to substitute a provider. `Setup.Snapshot()` exposes the
original preparation graph to Host adapters, including Flame's MCP source.
SQLite retains subordinate scope proofs separately from the enclosing
execution's exit and the Runner's later acknowledgement. Flame's package author
also uses `Manifest.Identity()` to compare its projected declaration with a
manifest. Both go through the same canonical encoding.

**Upgrade.** Rebuild browser plugins and their clients together. The new
source package, Bridge calls, Node entry, proof calls and record JSON are in the
[unreleased changelog](../CHANGELOG.md#unreleased). Convert a closed SQLite
backup before reopening old approvals using the [migration instructions](../sdk/go/sqlite/README.md#migrate-execution-protection).
The adjacent Flame runtime pins Frame v0.8.1. On upgrade, its
`runtime/internal/bootstrap/plugin_process_lifecycle_test.go` lines 88 and 102
need `State()` and the corresponding `host.AttemptState` constants.

**Verification.** The integrated code commit was
`032f0fbc2636c6da8d3d4d30e0d0030adb7dea15`. These checks passed on macOS
arm64 with `GOWORK=off`.

- `npm ci`, `go generate ./...` and `git diff --exit-code` verified the
  lockfile and generated sources. `make check` passed the import graph, Go
  race suite, vet, lint, 475 SDK tests, the packed SDK and the installed Python
  wheel (31 tests and a real Go Host). `govulncheck` found no vulnerabilities.
- `make example` and `make build` passed. The document indexer processed its
  input, the two stdio peers exchanged streams and cancellations, and the
  author projects reloaded through the local development Host.
- `FRAME_CHROME_EXECUTABLE="/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" ./scripts/check-browser-workflows.sh`
  passed all 18 tests. Chromium 158 exercised the document workbench's eight
  scenarios, including lost proof acknowledgement and recovery after Host
  termination, and both independent packed browser projects.
- `python3 scripts/go-consumer.test.py` and `python3 scripts/go-consumer.py`
  verified the packaged Go module. With the same Chromium executable,
  `python3 scripts/go-consumer.py --development` exercised the installed
  `framedev`, and `python3 scripts/go-consumer.py --managed-go` exercised
  cancellation and recovery with the installed Runner.
- `npm run check:pack` also passed on Node 24.22.1. The installed wheel and Go
  interoperability passed on Python 3.12.16 with
  `python3 scripts/check-python-sdk.py`.
- `CGO_ENABLED=0 GOARCH=amd64 GOOS=linux go build ./...` and its Windows
  equivalent passed. The distribution, Runner and SQLite tests cross-compiled
  for both targets. Native Windows Job Object/NTFS and Linux cgroup execution
  require their respective CI hosts.

## Eighteenth-round decisions and verification

Work continued in the clean `/Users/tangerg/Desktop/frame` checkout on local
`main`. The integrated code revision is `cc391ccf46ae2c93398914425feff0f9df5f671f`.

| Commit | Owner and removed path | Consumer evidence |
| --- | --- | --- |
| `926b62b` | The Host catalog captures one immutable JSON document for each Point member. The native reflection walker and snapshot-time encoder were removed. Typed Go reads decode the publication. The browser reads it directly. | Before the change, an encoder that published `"after"` left Go readers seeing `"before"`. Two independent browser snapshot leases and their replays now serve the original value with one encoder call. The buildcheck CLI exercised native selection and ordering. |
| `91d3f15` | A protected Use retains its original approval until the local close has settled. This replaces the second commit-state flag and settlement by bare Use ID. SQLite compares the complete request in the original epoch. | Reopening a temporary database reproduced a new Host settling a previous epoch's Use. Changed requests now leave the row protected. The original Realm proof recovers it. Callback mutation, lost acknowledgements and retries retain the original local proof. |
| `cc391cc` | Runner inspection, attachment and close resolve the same `AttemptRef`. The ID-only inspection request and validator were removed. Launch replay and terminal publication return the already matched record. | A reconnected client observed the original child. A different runner ID or epoch was refused. The client discarded another attempt's exit and diagnostic, and an actual `frame-runner` executable recovered the original wait receipt. |

**Changes for callers.** Use `candidate.MetadataJSON().String()` for wire data
and a supported JSON projection for native typed metadata. A custom protection
store implements `SettleUse(ctx, approval, proof)`. For a managed process,
call `client.Inspect(ctx, process.RunnerAttempt(record.Attempt))` and rebuild
both ends of the control socket. Existing SQLite files and Runner journals
already store the identities these calls require.

**Rescan.** The adjacent Flame runtime pins Frame v0.8.1 and binds its Points
as `value.JSON`. Its process runner comes from Frame. No new source migration
for these three changes was found there. The browser still needs
`Host.PrepareMetadata` to admit incoming JSON against a local projection
before acknowledging readiness. Realm recovery still needs an independent
execution exit proof after the local Lifetime is gone. The package builder
measures source files for the release inventory. The standalone process
development Host watches one script under a fixed interpreter and contract
for the lifetime of its private session.

**Verification on macOS arm64.** Set `GOWORK=off` and select the repository's
Node version. All commands below passed.

- `npm ci`, `go generate ./...` and `git diff --exit-code` confirmed that
  the committed generated sources match their owners.
- `make check`, `make example` and `make build` passed the full Go race
  suite, vet, lint, vulnerability scan, 475 SDK tests, 31 installed Python
  SDK tests, the packed SDK, example commands and stdio interoperability.
- `FRAME_CHROME_EXECUTABLE="/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" ./scripts/check-browser-workflows.sh`
  passed all 18 tests. Chromium exercised eight document recovery and
  publication scenarios and both independent browser author projects.
- `python3 scripts/go-consumer.test.py` and `python3 scripts/go-consumer.py`
  passed. The same consumer script with `--managed-go` tested the installed
  Runner's original exit recovery. With `--development` and the Chromium
  executable it exercised the installed development CLI and packed SDK.
- For the persistence check, binaries built from the starting revision
  wrote a pending Use, a settled Use and an acknowledged Runner exit to
  temporary state. Binaries built from the integrated revision reopened it,
  read the original local proof and settled the pending Use with the saved
  execution receipt. Re-run the current recovery paths with
  `go test -count=1 ./sqlite ./process/... ./cmd/frame-runner`.
- `CGO_ENABLED=0 GOARCH=amd64 GOOS=linux go build ./...` and the same
  command with `GOOS=windows` passed. Native Linux cgroup and Windows Job
  Object behavior remains covered by their platform jobs.

## Nineteenth-round decisions and verification

The local `main` checkout is `/Users/tangerg/Desktop/frame`. The integrated
code revision is `de28862a6d59e1bd130623e71110c33703559918`.

| Commit | Owner and removed path | Verification |
| --- | --- | --- |
| `b8a64b1` | `LocalPlan.execution.id` is the Host instance ID. The plan exposes the installed Unit through `unit.source`. The Runtime locates the original provider through the execution table. The second ID and instance registry were removed. | Two concurrent executions of the same installation served their own values. Relabeling a pending execution failed before setup. |
| `3d7d91c` | Each execution registers its objects by export name. A local slot resolves through its provider. A Use pins the exact object it borrowed. The Realm-wide object table and its register and release writes were removed. | Two executions with the same export name and object ID reproduced a failed borrow before the change. Both originals are now callable in one Use. A withdrawn object's reference cannot call its successor under the same export name. |
| `4618ebc` | Each import carries one local export, one remote descriptor or the explicitly absent contract. The Go kind enum, repeated selected contract and SDK's reconstructed binding objects were removed. The remote adapter takes the selected `{source, token}` directly. | A Go activation polled the local export of its original provider alongside an explicitly absent slot. Missing or competing sources and native remote routes failed before admission. Selected remote resources still closed after failure or cancellation. |
| `de28862` | The execution checks the complete module import and export declaration after loading. The binding loop only materializes approved values. | Three malformed later slots previously opened the first remote adapter. All three now fail before any remote adapter or unit setup runs. |

Upgrade the Go Host and browser SDK together after draining the running Realm
and its outstanding proofs. The generated peers at the baseline, first batch
and integrated revision each accepted their own plan and rejected the two
other shapes. A baseline Host wrote a pending execution and Use to a temporary
SQLite database. The integrated Host resumed its original Realm, settled the
obligations and acknowledged the repeated original proof. The durable rows
and proof format are shared across these revisions.

The adjacent Flame web application pins Frame v0.8.1. Its
`apps/web/src/features/plugins/adapters/componentModules.ts` loader and
`apps/web/tests/integration/runtime-http/plugins.e2e.test.ts` fixture need
`plan.unit.source` on upgrade. Its `apps/web/lab/scenarios/compositionTransport.ts`
fixture also needs the singular `unit` and the Host execution ID. These are
consumer changes in the Flame checkout.

The import graph and the current control paths were checked against the
previous rounds' ownership inventory. The Host still compares the entire
returned plan with the approved plan before admitting module execution. The
Realm's Use exit proof names the provider instances it held. The Bridge checks
that evidence against the original approval retained in SQLite across restarts.

**Verification on macOS arm64.** Use Node 24.22.2 and `GOWORK=off`.

- `npm ci`, `go generate ./...` and `git diff --exit-code` checked the lockfile
  and generated clients. `make check` passed the Go race suite, vet, lint,
  vulnerability scan, 483 SDK tests, the packed SDK checks and 31 Python tests.
- `make build` and `make example` passed, including the document indexer and
  Go/Node stdio interoperability. With `FRAME_CHROME_EXECUTABLE` set,
  `./scripts/check-browser-workflows.sh` passed all 18 tests, including eight
  document recovery and publication scenarios and both independent author projects.
  Earlier author runs hit their existing deadlines under concurrent builds. The
  serial run used the SDK tarball and `framedev` binary built from this checkout
  through `FRAME_DEV_SDK_ARCHIVE` and `FRAME_DEV_BINARY`. The author cases took
  29 and 14 seconds against limits of 120 and 90 seconds.
- `go test -count=1 -run TestHostReconstructionAcceptsOriginalProofWithoutRecreation ./browser`
  exercises durable recovery. The upgrade check used the same case with its
  child process built from `e5718fc` to write the starting database.
- `python3 scripts/go-consumer.test.py` and `python3 scripts/go-consumer.py`
  passed. The `--managed-go` profile exercised the installed Runner and its
  original recovery. The `--development` profile installed `framedev` and
  ran both independent Chromium author projects against the packed SDK.
- `CGO_ENABLED=0 GOARCH=amd64 GOOS=linux go build ./...` and the Windows
  amd64 cross-build passed. Platform-specific execution belongs to their native CI jobs.

## Twentieth-round decisions and verification

The integrated code revision in `/Users/tangerg/Desktop/frame` is
`cbf52439bf98b8f9fa4186c4b3fe553b03636701` on `main`.

| Commit | Removed maintenance path | Evidence from the public entry |
| --- | --- | --- |
| `f963faa` | The Bridge route registry, its capacity setting and its Use and execution cleanup scans were removed. The Host resolves a route from the ordered original Uses and supplies its event contract. | The HTTP handler returned that contract. A grant with another Use failed. An oversized grant left the single Host slot available for the next route. |
| `fd013e3` | Setup slots and dynamic operation receipts now retain only catalog keys. The catalog owns visibility and an accepted Use retains its original payload. | Two withdrawn 1 MiB objects survived 100 forced collections at the baseline after their final Use closed. Both now remain borrowable through that Use and become collectible when it closes, with the publisher still running. |
| `de04e68` | Withdrawing or proving a browser publication resolves its original operation receipt. The Bridge's membership-to-operation registry and its publish, proof and retirement writes were removed. | A foreign Realm was refused. A cancelled withdrawal left the original visible. Repeated withdrawal and proof for a 256-byte operation ID left a later publication intact. |
| `cbf5243` | All three author workflows hand their CLI and temporary directory to the test that created them. Teardown joins the original process before releasing its state. | A timed-out browser author had left a live CLI. A deliberate timeout with a waiting child now reports failure, reaps that PID and removes its directory. Both Chromium authors and the installed Node and Python process workflows passed. |

**Upgrade.** Drain active Realms and flush outstanding publication proofs before
upgrading the Go Host and browser SDK together. Pass `{id, use}` to
`runtime.route(grant, event, listener)` and set `host.Limits.MaxEventRoutes`.
Raw withdrawal takes `{authority, operationId: handle.operationId}`. Publication
exit evidence carries `publicationOperationId`. Snapshot selection uses the
candidate's catalog membership ID. Both generated peers accepted their
own grant, validation reply, withdrawal and publication proof and rejected the
other revision's shape in all four cases.

A baseline binary published and withdrew an object, recorded its exit, and
left a Use and execution outstanding in a temporary SQLite database. The
integrated Host read the old publication evidence byte for byte, resumed the
original Realm and acknowledged both original proofs twice. The execution
dependency set was empty after settlement. The existing file opens directly.
A search of the adjacent Flame apps, packages and runtime found zero direct
callers of the changed Frame wire contracts.

The final ownership check traced catalog selection, borrowed values and lost
acknowledgements. The Host catalog decides what can be selected. An accepted
Use pins the selected values. The browser outbox retains the actual local exit
until the Host acknowledges it.

**Integrated checks on macOS arm64.** With Node 24.22.2 and `GOWORK=off`,
`npm ci`, `go generate ./...` and `git diff --exit-code` verified the install
and generated files. `make check`, `make build` and `make example` passed,
including the Go race suite, vet, lint, vulnerability scan, 483 SDK tests,
31 installed Python tests, the document indexer and Go/Node stdio interop.
With `FRAME_CHROME_EXECUTABLE` set, `./scripts/check-browser-workflows.sh` passed
18 tests, including eight document scenarios and both independent author projects.
The two authors took 23 and 24 seconds with the candidate tarball and CLI.
The focused checks are `go test -race -count=1 ./sdk/go/host ./browser ./sqlite` and
`node --test examples/authoring/development/process.test.mjs` after `npm run build`.
The external package checks passed with `python3 scripts/go-consumer.test.py`
and `python3 scripts/go-consumer.py` in its default, `--managed-go` and
`--development` profiles. The development profile installed the candidate CLI
and ran both Chromium authors against its packed SDK. Cross-builds passed with
`CGO_ENABLED=0 GOARCH=amd64 GOOS=linux go build ./...` and `GOOS=windows`.
Platform-specific execution belongs to the respective native CI jobs.

**Release comparison.** From v0.8.1 (`83a6b37`) to `cbf5243`, the handwritten
framework and SDK implementation went from 45,587 to 44,942 physical lines.
The diff adds 6,215 and removes 6,860. This counts Go source, TypeScript under
`sdk/src` and Python under `python/frame/src/frame_sdk`, excluding tests, test
data, generated files, examples, scripts and conformance fixtures. Across the
same two revisions the Bridge's route and publication registries and the
SDK Runtime's Realm-wide instance and object registries were removed.

## Twenty-first round · repository layout

The integrated code revision is `404ca5d4de4e5e319cbe683031163d93f25ea740`
on `main` in `/Users/tangerg/Desktop/frame`. Counting each parent directory
of a Git-tracked file once and excluding the repository root, the tree went
from 78 directories to 70. Top-level directories went
from 21 to 18. Maximum directory depth is five at both revisions.

| Commit | Change | Verification |
| --- | --- | --- |
| `c7d54fd` | Four installable example commands share `examples/cmd/`. Go package directories now supply their binary names. | A consumer installed all seven framework and example commands. The document and browser generators reproduced their clients. |
| `765b0e3` | The native example owns the guide shipped by `frame new`. The CLI copies the embedded files by name. | The generated module passed its race tests independently. Its guide matched the example byte for byte and its relative links resolved. |
| `e35d231` | `sdk/typescript` and `sdk/python` own the packages. Python loads its three generated profiles directly from `frame_sdk`. | Both npm consumer profiles and the installed wheel passed. The npm export map and the three Python profile payloads matched the baseline. |
| `e5c7bbe` | TLS authentication lives in `process/remote` beside the session contract it opens. | An installed inspector client and server authenticated over loopback and agreed on document length, lines and digest. |
| `822708a` | The process package owns the Go/Node and Go/Python interop tests and benchmarks. Native, Node and recovery tests share one Runner startup and shutdown. | Both SDKs exercised the Go Host and the recovery cases started independent original and replacement Runners. |
| `644ac08` | The Go and TypeScript programs used to qualify installed artifacts live in `scripts/testdata`. | The tarball consumers executed and typechecked with minimal browser and full Node/React dependencies. |
| `404ca5d` | WASI guests share `wasm/testdata`. A 72-byte module isolates the incompatible import and the suite builds one real Go guest. | The original Go guest and its replacement failed acquisition with the same `fd_sync` signature mismatch. A control module differing only in that signature was admitted. |

**Migration.** Import `github.com/Tangerg/frame/process/remote`. Install
example tools with `go install ./examples/cmd/...`. The document indexer keeps
its Go Host and Node project together and runs with `go run ./examples/document-indexer`.
Use the two SDK roots above for checkout builds and `README.md` at the root of
`native.Template()`. Installed consumers import `@frame/sdk` and `frame_sdk`.
The adjacent Flame checkout has no direct imports of the former transport path.

**Integrated verification.** On macOS arm64 with Node 24.22.2 and
`GOWORK=off`, run `npm ci`, `go generate ./...`, `git diff --exit-code`,
`make check`, `make build` and `make example`. The gate covered Go races, vet,
lint, vulnerability scanning, 483 SDK tests and 31 installed Python tests.
With `FRAME_CHROME_EXECUTABLE` set, `./scripts/check-browser-workflows.sh` passed
all 18 tests. `python3 scripts/go-consumer.py` qualified a committed module in
its default, `--managed-go` and `--development` profiles. Linux and Windows
amd64 builds passed with `CGO_ENABLED=0`. The handwritten implementation counts
from the previous round's release comparison are 45,587 lines at v0.8.1 and
44,932 here.

## Twenty-second round · downstream SDKs and private execution

Work took place directly on `main` in `/Users/tangerg/Desktop/frame` from
`89cab846e5843bf0a8854f618af1828d2f5d6f38`. The integrated implementation
is `4b8f85460a8def4a5e7426953aee5ce61a5871aa`.

| Commit | Ownership change | Consumer evidence |
| --- | --- | --- |
| `c2ec71a` | The Go process SDK owns `Unit`, `ServeStdio` and the portable conversation. Host supervision lives in `managed`. | An independently compiled worker and Host negotiated, called and released over stdio. The worker dependency graph excludes SQLite and Runner. |
| `c3852ba` | The Go SDK kernel, Host, values and calling identity share the public `sdk/go` root. | Native Host installation and generated contracts passed. Go, Node and Python used matching generated wire profiles. |
| `41b1236` | `managed.Supervisor` owns local setup, daemon attachment and original exit observations. Go enforces `internal/runner` privacy. | A standalone Host started the installed daemon, observed its original identity and closed it twice. An external import of the private package failed at compilation. |
| `7d5e024` | Browser, remote, MCP, Wasm, distribution, retirement, contract generation and SQLite consume the same SDK under one Go module. | Installed example commands and the external Host exercised the relocated packages. The source import graph checks the dependency direction. |
| `0df204a` | A single browser SDK session owns module evaluation, polling, authenticated transport replacement and discharge of exit proofs. | Document preview and the two independent author projects used `connectRealm` or `connectAuthor` with a real Host. The application still chooses the artifact and approves its own imports. |
| `a07c2a8` | The scaffold command embeds a standalone native plugin and acceptance test. The full document example stays with its application. | The generated module installed its plugin and called the word-count service. Its dependency graph excludes all example packages and SQLite. |
| `5dfcb41` | `frame-migrate` owns the three historical offline migrations, each in one transaction on an existing database. | A closed temporary backup retained the original proof bytes. Invalid rows rolled back the schema and data. A missing database was left absent. |
| `6458fba` | Go interop and the npm package check use one installed Node worker fixture. | Tagged Go interop and the installed tarball exercised the same worker. |
| `4b8f854` | The SDK owns close retries. The application supplies fresh credentials for the original Realm when recovery requires them. | 1,030 transport replacements released superseded channels. A failed revalidation retained the original cleanup owner. Concurrent and repeated successful closes reused one acknowledgement. |

`9cf886d` and `f4c66a0` applied the repository's formatting checks to the
relocated imports and fixtures.

**What a downstream changes.** Import the Go kernel as
`github.com/Tangerg/frame/sdk/go` (package `frame`). Use `host.New` for
native admission, `process.ServeStdio` for a worker, and `managed.OpenLocal`,
`managed.DialSupervisor` or `managed.NewDaemon` for supervised execution.
A Host reads the exit with `supervisor.Observe(ctx, record.Attempt)`.
The browser entry exports `connectRealm`. An application can supply its
artifact fetcher and remote binding policy and call `session.reconnect(transport)`
when its credentials change. Future changes to the order of revalidation,
proof delivery and transport retirement belong in `sdk/typescript/src/browser/session.ts`.
Previously the author client and document preview both composed these lifecycles.

The Go package moves changed reflected schema identities in the process and
browser handshakes. Drain admitted sessions and acknowledge outstanding proofs,
regenerate clients, then deploy matching Host and SDK artifacts together.
These moves leave native contract names and SQLite records intact. The offline
command handles specific older evidence layouts on closed backup copies.
Until this layout is published, a Go consumer needs the candidate module from
a local proxy or a replacement pointing at this checkout.

The adjacent Flame checkout pins Frame v0.8.1 in `runtime/go.mod` and
`packages/go-sdk/go.mod`. On upgrade its `runtime/internal/bootstrap/instance.go`
must construct a managed supervisor. Its MCP restoration adapter can test
`frame.ErrUnconfirmedRelease` for unknown process ownership.
The browser integration in `apps/web/src/features/plugins/adapters/componentModules.ts`
must move its artifact loader, remote adapter and reconnect logic to one SDK
session. Flame's application policies and credentials stay with Flame.

**Measured effects.** Each directory counted here is a parent of a tracked
file. Dependency counts use `go list -deps` on macOS arm64 with Go 1.27.4 and
include the standard library.

| Scope | v0.8.1 (`83a6b37`) | Round start | Integrated implementation |
| --- | ---: | ---: | ---: |
| Top-level directories, including dot directories | 20 | 18 | 8 |
| Directories in the entire tracked tree | 70 | 70 | 70 |
| Handwritten Go, TypeScript and Python implementation lines | 45,587 | 44,932 | 45,261 |

The line count covers Go sources and the installable SDK sources, including
blank lines and comments. It excludes examples, scripts, tests, generated
files, test data and conformance fixtures. From the round start the Go worker
went from 236 dependency packages to 176 and `cmd/frame` from 313 to 226.
Leaf packages still separate guarantees such as physical child exit, Host
admission and SQLite transactions.

**Reproduce the checks.** Run from the repository root with `GOWORK=off`
and the Node version declared by the SDK. CI and the local release checks
exercise different entry points.

| Entry | Commands and coverage |
| --- | --- |
| Whole checkout | `npm ci`, `go generate ./...`, `git diff --exit-code`, `make check`, `make build`, `make example`. These check generated data, Go races, vet and lint, the vulnerability scan, the SDK suites, the wheel, the tarball and real stdio. |
| Browser application | Set `FRAME_CHROME_EXECUTABLE` to a Chromium executable, then run `./scripts/check-browser-workflows.sh`. It exercises the document preview, acknowledgement loss, Host reconstruction and both independent author projects. |
| Unpublished Go module | `python3 scripts/go-consumer.test.py`, then `python3 scripts/go-consumer.py` in the default, `--managed-go` and `--development` profiles. Each installs a committed candidate from a temporary module proxy. |
| Credential replacement | After `npm run build`, run `node --test examples/document/web/control-lifetime.test.mjs`. Run `npm run check:pack` to check the private export boundary from an installed tarball. |
| Offline data and portability | `go test -race -count=1 ./cmd/frame-migrate ./sdk/go/mcp`. Cross-build with `CGO_ENABLED=0 GOARCH=amd64 GOOS=linux go build ./...` and repeat with `GOOS=windows`. Native execution in this round was on macOS arm64. |
