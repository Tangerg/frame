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
| Command result, queued task and receipt | Business owner | An observation of the original operation |

Go consumers import `github.com/Tangerg/frame/sdk/go` and its subpackages.
The kernel owns service invocation and resource lifetimes. The Host owns
registration, installation and admission. Adapters translate between execution
realms and the same contracts. See the [source dependency graph](architecture-imports.md).

A service describes behavior. A Point collects contributions to which different
applications may apply different policies. A unit can consume imports with no
exports. Native Go declarations capture local types. Portable declarations
retain the admitted capability and derive identity from the published
descriptor. Register related declarations in one `Host.Register` call. For a
Point, the registered value contract determines its callable behavior.
[Host registration and typed access](../sdk/go/host/README.md)

Schema admission, typed Go decoding and generated contract projections share the
Go wire model. Use `value.Number` for exact numbers, `value.JSON` for opaque
JSON including null, and constrained strings for textual encodings. A custom
codec supplies both JSON directions and a value-receiver `JSONSchemaModel`.
Node and Python consume the generated dialect, formats, regular-expression
semantics and resource limits. Each runtime runs the shared corpus.
[Value model](../sdk/go/value/README.md) · [Contract generation](../sdk/go/contractgen/README.md) · [Conformance corpus](../sdk/go/value/testdata/schema-profile.json)

Define typed methods with `frame.NewTypedMethod`, bind their handlers with
`ImplementQuery` or `ImplementCommand`, and assemble the capability with
`frame.Implement`. Descriptor-only methods take explicit schemas through
`frame.AdmitMethod`. Calls validate before dispatch and check permission again
before entering the handler. Relays preserve a command's original ID. A lost
response or failed result projection after dispatch can leave the business
outcome unknown. Observe the same operation before deciding to replay it.
[Typed invocation](../sdk/go/typed_method.go) · [Process wire contract](../sdk/go/process/WIRE.md)

## Execution boundaries

1. Read one catalog Snapshot. Candidate provenance and Point metadata belong
   to that read. Each typed projection decodes its own view of the captured
   JSON. Apply the application's selection policy to those candidates.
2. Activate the chosen roots. Imports identify a slot, contract and optionality.
   A fixed empty provider list selects absence for an optional slot. A resolved
   binding records the actual providers, including their order within each slot.
   Declaration order across slots is immaterial.
3. Prepare that graph in its approved Realm. The Host reserves the original
   preparation before dispatch, validates the returned exports and publishes
   readiness with catalog membership. A shared instance retains its actual
   providers. Reuse requires the same setup identities and Realm affinity.
4. Acquire the resulting plan with an owner and scope. The Host checks the
   original grant and complete held graph both before and after slow work.
   Ownership cycles are refused. A child Use inherits its parent's execution,
   Realm and scope. A fenced scope cannot authorize a new use.
5. Borrow the approved object during its Access interval. Withdrawal closes
   admission to the withdrawn graph. Already accepted Uses retain their own
   objects and permission until retirement. An Event delivery enters each
   distinct participating Use once and rechecks it after the callback.

`StartUnit` reserves a start claim on the original instance. Independent starts
get independent claims. Copies share one claim, and the final stop retires its
instance. Watches and running handles refer to the same private owners across
copies. Overflow requires a fresh Snapshot. [Host lifecycle and catalog](../sdk/go/host/README.md)

## Installation and offline tools

Build and list artifacts in the manifest before packaging. The CLI packages
immutable bytes, inspects integrity and verifies the administrator's trust
policy offline. Verification can use a digest pin or a signing key. Parse the
versioned diagnostic code on stderr when a command fails.
[CLI commands and trust results](../cmd/frame/README.md)

A distribution lease retains verified content. `Lease.Install` supplies its
manifest to the Host. Native units need compiled setup functions. External
profiles need a registered driver that understands the archive unit. The
application's trust and retention policies govern import and collection.
[Artifact sources, trust and leases](../sdk/go/distribution/README.md)

Installation transitions use the Host's bound admission and durable authority.
`InstallationConclusion(err)` reports whether the transition committed, was
rejected or needs recovery. `Host.Restore(ctx, plugins)` obtains committed
records in one maintenance interval after original Uses and executions retire.
A late confirmation can advance only the scope revision its transition admitted.
[Host recovery](../sdk/go/host/README.md) · [SQLite state directories](../sdk/go/sqlite/README.md#reopen-and-replace-a-state-directory)

## Restoring accepted work

Persist `BindingPlan.Snapshot()` when a business transaction needs durable routing.
The snapshot must identify the original declared setup slots, including held
providers that can be realized in the intended Realm. Dynamic publications can
reuse a withdrawn name but retain their own operation and membership identities.
Retry a native publication with its original prepared request.

Configure the Host's `ReadAcceptedBinding` at composition. Its loader authorizes
the record against the request's scope and reads the binding accepted by the
business transaction. `AcquireRecord` then realizes that graph. An application
can compose several Hosts under a common application Lifetime. Each Host
controls admission to its own graph. [Runnable document queue](../examples/document/README.md) · [Host bindings](../sdk/go/host/README.md)

The protected attempt or Use reserves cleanup capacity before durable approval.
A definite refusal leaves no settlement obligation. A committed approval keeps
its settlement even if the caller loses the acknowledgement. An indeterminate
write requires recovery against the same full request and epoch. Business
receipts and execution protection each settle their own fact.
[SQLite submission and execution protection](../sdk/go/sqlite/README.md)

## Local causes and terminal close reports

Go lifetime and admission handles share private state. A copy retains the
same authority. A zero handle is unissued. A Lifetime owns its first cancellation
cause, entered work, resources and close operation. A cancelled wait releases
the observer. Only the resource or execution owner can establish release.

| Caller needs | Operation |
| --- | --- |
| Request shutdown or join its progress | `BeginClose` returns the original Close. `Close.Wait` joins cleanup ready to run, including work unlocked by late proof. |
| Inspect the outcome of all resources | Read the bounded `CloseOutcome`. Use `errors.Is` for the stable close-failed and release-unconfirmed categories. |
| Inspect local errors across asynchronous shutdown | Retain `lifetime.ObserveCloseCauses()` before closure. Use `Err()` and `CloseCauses.Join` to inspect and compose original causes. |
| Establish terminal release | `Close.ReleaseProof` returns proof only after the original Lifetime releases. |
| Wait for a protected Use to retire | `Use.Close` joins physical release and durable settlement. A later explicit close can retry a known failed settlement. `Use.WaitRetired` joins full retirement. |

An acquired resource remains owned even when creation completes during
cancellation. Cleanup panic leaves release unconfirmed. The original handle can
supply late proof. Terminal handles retain bounded diagnostics. The caller
holding a local cause observation controls the lifetime of the underlying
errors. [Resource acquisition](../sdk/go/resource.go) · [Close and proof](../sdk/go/close.go) · [Local causes](../sdk/go/close_causes.go)

## How a host chooses an execution protocol

| Execution boundary | How to compose it | What establishes completion |
| --- | --- | --- |
| Native Go | Install compiled units into the Host. | The original instance Lifetime joins its work and resources. |
| Managed local process | Register the profile's driver, supervisor and durable authority. Supply the executable and its environment explicitly. | The Runner observes the direct child's exit. Descendants and external effects have their own owners. [Managed processes](../sdk/go/managed/README.md) |
| Remote service | Authenticate the endpoint and bind the exact peer and target. | The admitted session and original handler account for the work they own. [Remote sessions](../sdk/go/remote/README.md) |
| MCP | Map the selected peer's tools to declared methods and granted reverse calls. | The broker joins its own callbacks and closes the listener. The Runner still owns local child exit. [MCP adapter](../sdk/go/mcp/README.md) |
| Browser | Bind the Go bridge to its Realm and open `connectRealm` in the browser. | The Realm reports immutable proof for its original execution through the authenticated control channel. [Host bridge](../sdk/go/browser/README.md) · [Realm SDK](../sdk/typescript/src/browser/README.md) |
| WebAssembly | Register the transform or WASI driver with its resource limits. | Each invocation joins the original engine call and closes its guest. [Wasm adapter](../sdk/go/wasm/README.md) |

Host authorization gates framework calls. Native and local process code run
with their OS permissions. A peer catalog, disconnected stream or cancelled
observer cannot grant new providers, settle a command or certify physical exit.

## Upgrading a Host and its SDKs

Process and browser wire identities include reflected Go package paths. When a
profile changes, drain existing sessions and have the original Host acknowledge
outstanding exit proofs. Regenerate clients, deploy matching Host, Runner and
SDKs together and open fresh sessions. Rebuild and approve affected plugin
archives. After a schema change, settle outstanding work with its original Host
and regenerate development data in a fresh state directory.
[SQLite state lifecycle](../sdk/go/sqlite/README.md#reopen-and-replace-a-state-directory) · [Verification workflows](../DEVELOPMENT.md)
