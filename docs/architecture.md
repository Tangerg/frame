# Contracts, owners and operation results

A Frame application chooses implementations and authorizes business operations.
The Host admits and protects the exact binding chosen for a caller. The owner
that performs an operation supplies the evidence of its outcome.

## Contract and value owners

| Fact | Authority | What another component can retain |
| --- | --- | --- |
| Service identity and callable behavior | Published descriptor and the registered capability | A contract reference, its digest and its typed projection |
| Exact JSON, schema admission and codec agreement | Go value profile | Generated SDK profiles, a captured JSON value and its validation result |
| Installation, selected release and enablement | Host installation transition and its durable authority | One admitted release and configuration per installation in a frozen graph |
| Candidate order and authorization | Host application | A selection from one immutable catalog snapshot |
| Exact providers and optional absence | Original binding plan | Ordered providers per slot, including an explicitly empty selection |
| Permission to use that graph | Host admission and the original scope generation | A Use retaining the approved instances |
| Work, cancellation and physical resource release | Original Lifetime | Work handles, the close operation and its release proof |
| External execution and exit | The Runner, browser Realm or other execution owner | Evidence for the particular attempt in its original authority and epoch |
| Whether a browser request can still create something | The Bridge, by the latest command in each slot of the Realm | The command that the Runtime repeats or withdraws |
| Command result, queued task and receipt | Business owner | An observation of the original operation |

### Go author and host boundaries

The Go module has two public package trees. A plugin compiles against
`github.com/Tangerg/frame/sdk/go`. Applications choose the packages they
need from `github.com/Tangerg/frame/runtime`. The dependency runs from
the runtime to the SDK. Only a plugin's integration tests need a real Host.

| Task | Package and contract |
| --- | --- |
| Declare a service, point or event | `sdk/go` provides `frame.NewContract`, `frame.NewPoint`, `frame.NewEvent` and their portable projections. |
| Define a native plugin | `frame.Define` captures the release. A `frame.Setup` gives its unit the selected imports, configuration and resource lifetime. |
| Serve a process or TLS unit | `sdk/go/process` owns the server. `sdk/go/remote` authenticates incoming connections. `sdk/go/wire` publishes limits and protocol errors. |
| Install and activate plugins | `runtime/host` owns registration, provider selection, grants and admission. Drivers receive `host.Setup` to verify the original execution. |
| Connect a driver | `runtime/transport` owns outgoing connections, grants and handshake failures. `runtime/managed` launches local programs. `runtime/remote` dials authenticated endpoints. |
| Compose an application | `runtime/browser`, `runtime/mcp`, `runtime/wasm`, `runtime/distribution`, `runtime/sqlite` and `runtime/retirement` are independent host choices. |

When migrating, move author declarations and native callbacks to `frame`.
Use `unit.Declaration` when iterating the detached units from `Plugin.Units()`.
Move host imports to the runtime tree. The versioned process handshake and
browser control messages retain their original identities.

A service describes behavior; a Point collects contributions to which
applications apply their own policies. Native declarations capture local Go
types; portable declarations derive identity from the published descriptor.
Register related declarations in one `Host.Register` call.
[Host registration and typed access](../runtime/host/README.md)

Schema admission, typed decoding and generated projections share the Go wire
model: `value.Number` for exact numbers, `value.JSON` for opaque JSON including
null, and constrained strings for textual encodings. A text codec crosses as a
string; any other custom codec supplies both JSON directions and a
value-receiver `JSONSchemaModel`. Node consumes the
generated dialect and limits, and both runtimes run the shared corpus.
[Value model](../sdk/go/value/README.md) · [Contract generation](../sdk/go/contractgen/README.md) · [Conformance corpus](../sdk/go/value/testdata/schema-profile.json)

In Go, a `frame.Service` is an immutable binding to one capability. Copies
retain the original binding. A zero service cannot be published or called.
Build a capability with `frame.NewCapability(reference, method.Method())` or
admit an external descriptor with `frame.ParseCapability`. Supply exactly
one implementation per member to `frame.Implement`.

- Typed handlers use `ImplementQuery` or `ImplementCommand`.
- Wire handlers use `method.Handle(handler)` or `method.HandleStream(handler)`.
- A transport uses `frame.Transport.Bind` and owns the evidence of whether
  the call reached the peer.

Use `service.Invoke` or `service.Stream` on the same handle. The binding checks
the method, call kind, input, chunks and final output. Typed callers must match
the entire method identity, including its target. Publisher descriptions do
not affect identity. To preflight a call, keep the invocation returned by
`method.AdmitInvocation`. A local relay can reuse that admission only for
the same method. Each receiving process checks its own binding.
Relays preserve a command's ID. Observe the operation before replaying it
when a lost response leaves its outcome unknown.
[Typed invocation](../sdk/go/typed_method.go) · [Process wire contract](../sdk/go/process/WIRE.md)

## Streaming and handler outcomes

Use `frame.Send[value.JSON]` for a wire-level sender and `frame.Send[Chunk]`
for a typed one. A sender belongs to one call. Each delivery waits for the
receiver, and the producer must await it before sending again or returning.
`frame.RunStream` owns that interval for native handlers and process adapters.
It joins pending deliveries and rejects late sends with `frame.ErrClosed`.
The Node SDK seals `emit` before signalling that the handler has finished.
An abort callback that emits at that point receives `closed` and cannot
change the original result or refusal.

A delivery failure leaves the outcome unknown even if the producer returns a
result or a business refusal. Only the handler can establish a definite
refusal. A panic, cancellation or unconfirmed outcome
cannot establish a refusal. Input rejection before dispatch remains distinct.

## Execution boundaries

1. Plan the roots. A fixed empty provider list selects absence for an optional
   slot; the plan records the actual providers in slot order.
2. Activate the plan in its approved Realm. The Host reserves the preparation,
   validates the exports and publishes readiness with membership. Reuse requires
   the same setup identities and Realm affinity.
3. To choose among Point members, read one catalog Snapshot, apply the
   application's selection policy to its candidates and capture the result as a
   plan; provenance and Point metadata belong to that read.
4. Acquire a plan with an owner and scope. The Host checks the grant and the
   whole held graph before and after slow work; a child Use inherits execution,
   Realm and scope, and a fenced scope authorizes nothing new.
5. Borrow the object during its Access interval. Withdrawal closes admission;
   accepted Uses keep their objects until retirement. An Event delivery enters
   each participating Use once and rechecks it after the callback.

`Start` reserves a start claim on the root instance of a plan; copies share it
and the final stop retires the instance. [Host lifecycle and catalog](../runtime/host/README.md)

## Installation and recovery

The CLI packages immutable bytes, inspects integrity and verifies trust offline
with a digest pin or signing key. [CLI](../cmd/frame/README.md) A distribution
lease retains verified content and `Lease.Install` supplies its manifest; native
units need compiled setup functions and external profiles a registered driver.
[Artifact sources, trust and leases](../runtime/distribution/README.md)

`InstallationConclusion(err)` reports whether a transition committed, was
rejected or needs recovery. `Host.Restore(ctx, plugins)` projects committed
records after original Uses and executions retire.
[SQLite state directories](../runtime/sqlite/README.md#reopen-replace-and-back-up)

Persist `BindingPlan.Snapshot()` when a business transaction needs durable
routing, and configure `ReadAcceptedBinding` so `AcquireRecord` realizes the
graph the transaction accepted, authorized against the request's scope.
[Runnable document queue](../examples/document/README.md)

A protected attempt or Use reserves cleanup capacity before durable approval. A
definite refusal leaves no obligation; a committed approval keeps its settlement
even when the acknowledgement is lost; an indeterminate write recovers against
the same request and epoch. [SQLite submission and execution protection](../runtime/sqlite/README.md)

## Close reports

Lifetime and admission handles share private state; a zero handle is unissued. A
Lifetime owns its first cancellation cause, work, resources and close. A
cancelled wait releases only the observer. When a caller interrupts `Close.Wait`
or `Close.WaitReleased`, the error includes the cancellation cause and the
observed close status. Check `frame.ErrUnconfirmedRelease` and
`frame.ErrCloseFailed` with `errors.Is`. A later wait observes the original
operation independently of the earlier cancellation.

| Caller needs | Operation |
| --- | --- |
| Request or join shutdown | `BeginClose` returns the original Close; `Close.Wait` joins ready cleanup, including work unlocked by late proof. |
| Inspect the outcome | `CloseOutcome`, with `errors.Is` for close-failed and release-unconfirmed. |
| Keep local causes | Retain `lifetime.ObserveCloseCauses()` before closure; compose with `CloseCauses.Join`. |
| Establish release | `Close.ReleaseProof` returns proof only after release. |
| Retire a protected Use | `Use.Close` joins release and settlement; `Use.WaitRetired` joins full retirement. |

Shutdown joins cancellation notices for resources acquired by finishing work
before starting cleanup. A cleanup panic or a callback that exits without a
result leaves release unconfirmed until the original handle provides proof.
Keep that handle with the adapter observing the real exit. The Lifetime
discards spent callbacks and waits for proof without a background waiter.
Proof resumes cleanup of eligible providers, including after an earlier
`Wait` reported an unconfirmed release. A callback still running keeps its
providers until it returns.

An error's display text cannot change that proof. Close captures a bounded
diagnostic for each new failure and keeps original errors available to local
observers through `errors.Is` and `errors.As`. For other display boundaries,
use `frame.Diagnostic(err)` outside locks. It waits for the formatter and
isolates a panic or goroutine exit. Use `frame.CaptureError(err)` when
wrapping a callback error or retaining it for later display. It captures the
same bounded text once and keeps the original cause available for inspection.
[Resource acquisition](../sdk/go/resource.go) · [Close and proof](../sdk/go/close.go) · [Local causes](../sdk/go/close_causes.go)

## Execution protocols

| Boundary | Composition | Completion evidence |
| --- | --- | --- |
| Native Go | Install compiled units. | The instance Lifetime joins its work and resources. |
| Managed process | Register the driver, supervisor and durable authority with an explicit executable and environment. | The Runner observes the direct child's exit. [Managed processes](../runtime/managed/README.md) |
| Remote service | Authenticate the endpoint and bind the exact peer and target. | The session and handler account for their own work. [Remote sessions](../runtime/remote/README.md) |
| MCP | Map the peer's tools, prompts or resources to declared methods. | The session closes; the Runner owns local child exit. [MCP adapter](../runtime/mcp/README.md) |
| Browser | Bind the Go bridge to its Realm and open `connectRealm`. | The Realm reports proof for its execution over the control channel. [Host bridge](../runtime/browser/README.md) · [Realm runtime](../runtime/typescript/src/browser/README.md) |
| WebAssembly | Register the transform or WASI driver with resource limits. | Each invocation joins the engine call and closes its guest. [Wasm adapter](../runtime/wasm/README.md) |

Native and local process code run with their OS permissions. A peer catalog,
disconnected stream or cancelled observer cannot grant providers, settle a
command or certify exit.

## TypeScript author and host boundaries

The [TypeScript SDK](../sdk/typescript/README.md) projects Go contract references,
enum values, identity constraints and shared lifetime limits. Native unit setup
and the Node process server are author APIs. Browser plans, transport,
credentials, execution and exit proofs belong to the
[TypeScript runtime](../runtime/typescript/README.md). It consumes the SDK as
a peer and generates its control decoders from the Go bridge.

Hosts import browser connections, selection and `RealmError` from
`@frame/runtime/browser`, author connections from `@frame/runtime/browser/author`,
wire messages from `@frame/runtime/protocol` and mounting from
`@frame/runtime/react`. Plugin code imports `ContractRef` from `@frame/sdk`,
`readResponseBytes` from `@frame/sdk/browser` and `useLifetime` from
`@frame/sdk/react`.

## Upgrades

Process and browser wire identities include reflected Go package paths. When a
profile changes, drain sessions, acknowledge outstanding exit proofs with the
original Host, regenerate clients and deploy Host, Runner and SDKs together.
After a schema change, settle work with the original Host and regenerate data in
a fresh state directory. [Verification workflows](../DEVELOPMENT.md)
