# Browser Host adapter

This package owns the browser control DTOs, their TypeScript projection, the authenticated Go driver and its HTTP port.
The Host supplies its original SQLite Store for Realm credentials and execution protection.
Root Use admission takes the exact instance from the prepared Host plan and
checks its original selection again at handoff. A child inherits its parent's
execution and enters through the parent Use grant.

`WriteTypeScriptTypes` derives fields and omission from the admitted Go wire
declaration. Custom codecs project their explicit `JSONSchemaModel`, including
`value.Number` through the SDK's exact `JSONNumber` representation. Pointer
fields do not introduce null; `value.AllowsNull` owns that distinction for
decoding and projections. String enums declare their vocabulary through
`JSONSchemaEnum`, shared by Go admission, portable schemas and TypeScript.
Enum values require a string wire model and a value receiver. A vocabulary must
contain distinct UTF-8 strings and cannot be empty; an omitted empty enum would
otherwise publish an unconstrained string. Codec and model vocabularies narrow
one another by intersection, including through composed encoding models.
Map keys must remain plain string encodings: codecs and enum constraints on a
key are refused before schema publication because they cannot be projected.
Native-width and 64-bit integers use `JSONNumber`; fixed-width integers of at
most 32 bits remain JavaScript numbers. A generated DTO cannot narrow a wide
Go integer to the JavaScript safe integer range. Instantiated generic types
receive target-language names shared by declarations and references; colliding
projected names are refused before publication.
Malformed, cyclic or unsupported models fail before any output is published.

`WriteTypeScriptHTTP` projects application-owned GET queries and POST JSON
operations from the same declarations used to bind their Go handlers. Each
operation fixes its method, static path, input, output and success status;
the generated `httpRequest(name, input)` captures the method, encoded path,
body and expected status. Its `decode(value)` checks the reply for that exact
operation. Generated checks
reuse the original Go field, enum and codec models, including exact integer
ranges. A JSON null result remains distinct from an acknowledgement with no
result. GET inputs use query parameters so URL path normalization cannot change
their identity. Invalid declarations and generated value-name collisions fail
before publishing bytes.

Construct a Host with a SQLite Store as its authority, pass the Host and module
source to `NewBridge`, and register the Bridge as its `browser-js` driver. `ModuleSource` projects an approved unit to
one immutable artifact. Configured Points are captured at construction and must
be valid Point references with unique names: the Snapshot request selects a
configured contract by name. This configuration never owns Host membership.
Opaque installation configuration is withheld by
default; `PublicConfiguration` must explicitly project data intended for the
browser. Optional `RemoteSource` adapters bind real Portable transports to exact
approved imports and register their resources with the original Setup.
The Host's semantic contract registration is shared across Realms. The Bridge
validates each host-side `Object` against its exact instance, export and contract;
a native Go registration of the same reference does not impose a Go value type
on the JavaScript implementation. Native objects remain in their original Realm.

Bootstrap callers create an operation ID and a random resume token before
calling `OpenRealm`. The operation-to-Realm mapping and only a credential
verifier are durable. A lost response can recover that original Realm without
creating another one. If registration's commit is unconfirmed, the current
Bridge retains the original admission slot until that opening can be confirmed
on replay. Replaying a sealed Realm or authenticating after Host reconstruction
grants cleanup authority only. The trusted in-process `Credentials` projection
lets application composition reuse the original session without a second Realm
registry. It is absent from `Handler`.
Realm identity encodes both components independently. Its bounded `HostRealm`
affinity is a digest of that exact tuple, and credential authentication uses the
same encoding. Punctuation and individually maximal valid names cannot merge
Realms or change which execution a proof can release. Credentials are opaque;
their capacity derives from the component limits and signature size.
This identity format requires fresh development state; earlier Realm affinity
records and credential encodings are not migrated.
`Credentials.maxMessageBytes` projects the Bridge's `MaxMessageBytes` limit;
the application passes that value to its browser control transport. A failed
credential read preserves its storage or cancellation cause. Only a missing
credential or a mismatched verifier is an authentication refusal.

`Handler` accepts authenticated POST requests containing `{method,input}` and
returns the published control DTO. The application owns TLS, origin policy and
bootstrap authentication. The bearer credential belongs to a Realm and must
never appear in plugin configuration, artifact URLs or logs.
The envelope and method inputs pass through the same `value.DecodeValue` shape
admission that owns generated field presence and nullability. A missing or null
collection is refused before dispatch; an explicit empty collection remains valid
when the method permits it.
The complete wire model, including enum membership, integer bounds and fixed
array lengths, is admitted before any custom decoder runs. A codec cannot waive
its declared model or a sibling's required field, and a refused value cannot
partially replace its destination. Codecs retain their own additional domain
validation and original error causes after admission.
The same Go declarations generate the SDK's executable protocol checks.
`decodeProtocolValue` admits a captured value against its named Go wire model;
JSON capture alone never establishes a domain type. Arrays must contain every
declared element as an own property, including in direct in-process adapters.
Control
encoding, identity comparisons, capacity reservations and persisted evidence use
one deterministic JSON policy: nil collections encode as empty collections,
with the same string escaping used when reserving maximum exit identities.
Unknown fields, incorrect nulls and invalid enum values cannot become a valid
SDK acknowledgement merely because the HTTP status was successful.

`WriteControlProtocol` generates the Go `Protocol` and SDK `PROTOCOL` constants. The
identity covers method input and output schemas, mutation semantics, public
error categories and the shared envelope and validation constants. A changed
control contract requires a matching peer before a plan can run.

The Host instance being prepared is `LocalPlan.execution.id`. Its generation
binds control messages to the original execution. The installed Unit is
`unit.source`. The Realm receives `configurationJson`, and the Host keeps its
original configuration identity in the binding. The Host prepares providers
before their consumers. Each slot carries its exact local export, its remote
source and token, or its explicitly absent contract. The Realm pins the original
providers across admission and setup. An object's `export.instanceId` identifies
the execution that produced it.

`Poll` returns complete pending plans and fences without transferring execution
responsibility. Each response reflects the current owners directly, and callers
process its complete contents. The Runtime reserves its original execution and
exit owner, then calls `AdmitPlan` before loading code. `admitted` permits preparation;
`cleanupRequired` permits only the original exit proof. `notAdmitted` and `settled`
observe the original Host's durable settlement and let an unstarted Runtime
release its temporary reservation. A transport or authentication error provides
no such observation. The same LocalPlan resolves a lost admission reply without
inventing another execution. `Ready` belongs to the original admitted Runtime
preparation; an unadmitted execution cannot contain an accepted Ready report.
An exact accepted Ready replay remains accepted after instance retirement or
Realm sealing. Its original report owns that historical decision; current
availability can refuse a new report but cannot rewrite an earlier acceptance
or republish retired exports.
The execution owns registration, admission, fencing and Ready transitions;
fencing never transfers or settles the exit obligation. Only the Core Host
publishes exports. Each prepared object identity names exactly one export;
a prepared Point carries its encoded metadata in that same entry. The Host
checks every identity and declared export before it decodes Point metadata
and publishes the batch. Point acquisition retains the original
multi-Point Snapshot and candidate provenance. Trusted consumers use
`AcquirePlan` for a fresh declaration plan created in the target Realm; its
candidate and setup premises remain subject to the Core's final admission.
`ActivateUnit(ctx, token, root)` prepares the unit in the Realm authenticated
by the Bridge and returns the original execution ID and generation. Both
activation and root plan acquisition require the installed root's driver to
be this Bridge before the Host dispatches setup.
`AcquirePlan` consumes a `framehost.BindingPlan` value handle. Its operation identity
and Host acquisition retain the same original graph while receipt persistence
or preparation is waiting. Core Snapshot handles likewise retain candidate
provenance independently of caller-owned variables.
A child Use inherits its original accepted parent. The Bridge persists its
Use approval before handing a grant to JavaScript. Durable business records
are restored at their original owner through Host.AcquireRecord.
Each grant carries its original operation and parent Use identity. Acquisition
and direct grant acceptance materialize that same local owner. Replaying an
accepted operation observes its historical receipt; it does not revive a
released Use. A new materialization must pass current Host validation.

Each wire Snapshot is a Realm-owned selection lease. Callers create
`SnapshotRequest{OperationID, Points}` before dispatch; the returned Snapshot ID
is that original operation ID. The Bridge reserves capacity before capturing
the Host's selection. Concurrent requests and retries after a lost response
observe the same capture and candidate tokens. Changing the requested Points
under that ID is a conflict; a different Realm cannot observe or close it.
Snapshot is a mutating control operation, so an incomplete response leaves an
unknown outcome rather than permission to capture again.
Snapshot copies the JSON captured when each Point member was published.
Opening or replaying a lease never runs a plugin's metadata encoder.
Dynamic publication preserves the same failure boundary when a metadata decoder
panics or exits: observation and replay cannot report an empty successful result.
Ready and dynamic publication pass `Host.PrepareMetadata` results to the Core.
The original wire value remains authoritative; a local Go decoder cannot replace
it through a second encode. Ready revalidates its original execution after metadata
preparation, including cancellation and recovery raised inside a decoder.
Ready and withdrawal return `DecisionResult`; neither can carry a publication
identity. `PublicationResult` belongs only to publishing and observing a dynamic
publication. The Runtime rejects a publication identity beside a refusal or an
unknown decision, and an acceptance beside a problem, before advancing its
outcome or releasing its object.
One closed business result owns the grant, publication, publication refusal,
snapshot completion or failure. The receipt reservation owns delivery separately;
an uncertain archive cannot replace an already accepted business result.
Receipt admission rejects contradictory results, foreign operation identities and
persisted approval tokens. Approval tokens are derived only by the signer.
Failure categories are captured once before completion, then projected to receipt
codes and HTTP problems from the same vocabulary. Arbitrary diagnostic methods
cannot interrupt completion or be replayed while encoding a receipt.

`Acquire` takes the original lease exactly once when its operation is admitted,
including an attempt whose selection later fails. Repeating that acquisition ID
observes its original grant or refusal. Retrying a Snapshot after consumption or
close returns `ErrClosed`; its receipt can never reconstruct candidate provenance.
A fresh selection requires a fresh Snapshot operation ID.

`CloseSnapshot` discards a pending lease and is idempotent after close or
acquisition. It accepts the caller-known ID even when the capture reply was lost.
A close that arrives before capture records a terminal receipt, so a delayed
request cannot recreate the lease after cleanup was acknowledged. Closing does
not cancel an admitted acquisition or release a Use. Close abandoned and read-only
snapshots explicitly. Realm sealing and cleanup-only reconnect discard all of
that Realm's pending leases. Concurrent completion cannot insert a lease after
sealing. Completed receipts occupy the existing authority-epoch journal rather
than unbounded in-memory tombstones.
An unacknowledged receipt reservation retains its original operation until the
Store settles that exact identity or proves that it rolled back. Closing the
caller-known Snapshot ID joins this settlement; it never reserves a competing
close identity. A close that reserved the ID first remains terminal even if its
reservation acknowledgement was lost.

Reconnect seals a Realm only when its original authority or execution is known
to be stale or closed. Caller cancellation and an unavailable admission gate
preserve their original errors and leave the Realm eligible for a later retry.

`SealRealm` revokes new work in one Realm without fencing other windows using the
same installation. An admitted plan remains protected until its original proof
arrives. A Use proof releases the original parent-to-child delegated closure,
including an unknown child acknowledgement. An execution proof releases only
that original execution's Uses. Proof acknowledgement waits for durable release;
replaying exact evidence completes interrupted protection and projection settlement.
The original Lifetime allocates one `closeId`. The Bridge uses it as the receipt
key for that execution and echoes it after settlement. Reusing the close to
settle another scope conflicts with its recorded evidence. A publication exit names the original publishing operation. Its receipt identifies
the owning Realm, execution and catalog membership. The Bridge verifies withdrawal
against the Host catalog before recording the exit. An exact replay reads the
recorded evidence.
The parent proof fences the complete live descendant closure before joining
admissions and reading durable protection, so a completed child admission cannot
disappear between those observations or admit another descendant during release.

The Realm application's Lifetime owns root Uses. A provider execution cannot own
an application borrow of its own exports: that would create a release cycle.
Delegated Uses remain children of their original parent Use. Each Use retains its
exact execution and scope identity for proof validation; changing its application
owner does not widen the resources an execution proof can release. The Realm
Lifetime survives the request that opened it. Sealing begins its close and retains
its actual Uses until their original proofs arrive. A cleanup-only reconstructed
session creates no new application owner.

A Bridge admits only Setup values from its original Host. A plan returned by Poll
remains unstarted until `AdmitPlan` transfers responsibility to its reserved
Runtime owner. The Host settles an unadmitted plan with its original
`not-admitted` proof and retries it if persistence fails. An admitted execution
requires its execution owner's proof or its document host's witnessed destruction. A bounded browser scheduler can
defer plans without acquiring cleanup duties for work it has not admitted.

A host that owns the original execution environment may call `OpenDocument`
and pass only its Credentials to the page. After observing destruction of that
exact environment, it calls `Document.Destroyed`. The Bridge fences the Realm,
records destruction for its ID and epoch, and settles its local executions and
Uses. A reconstructed Bridge finishes any settlement interrupted after the
observation was committed. The development host binds this handle to the Wait
of a child that hosts the original document in its own process. Its Chromium
coordinator relies on the original page's close acknowledgement. Browser navigation, socket loss, and missed
heartbeats carry no such evidence. `Bridge.Retained` lists the outstanding
Realm, execution, Use, and release identities. Business operation outcomes
remain with their own receipts.

The original execution enters the local cleanup set before attempt persistence.
`Poll` exposes it only after the transaction confirms approval; local retention
does not authorize Runtime creation. Resource close, Realm sealing and admission
cleanup all join the same approval completion barrier, including on panic. A
definite refusal releases the local reservation directly. An uncertain
approval settles the original complete request through `SettleAttempt`, without
a separate lookup that guesses which stored request wins. The execution retains
its original resource and commit conclusion directly, without a registration
wrapper or an error-derived uncertainty flag.

MaxRealms bounds resident Realms and MaxPending bounds active control identities.
The Host's `Limits.MaxEventRoutes` bounds native and browser routes together. A control identity keeps
one slot through receipt lookup, execution and archival retry. A single Snapshot
occupies one lease slot regardless of its Point count. Request and response limits
bound that capture's payload. On seal, an empty Realm relinquishes its slot. Its
credential can still submit idempotent cleanup observations. Completed control
replies live in the original authority epoch's SQLite receipt journal and do not
consume active capacity.
`sqlite.Config.MaxRealmHistoryBytes` separately bounds retained Realm credentials
and control receipts, including unfinished receipt reservations. Each new control
operation reserves its maximum receipt before capture, selection consumption,
activation or publication. Completion replaces the reservation with the actual
encoded reply. Exhaustion returns `ErrCapacity` before responsibility is accepted;
original observations, accepted snapshot cleanup, withdrawal and exit proofs still progress.
Rebuilding the Host rotates the epoch and its signing key; use ResumeRealm to
submit the old execution's proofs on the new cleanup-only channel.

`MaxMessageBytes` bounds complete encoded control requests and responses,
including their envelopes. Before persisting an attempt, the Bridge checks its
plan admission, declared Ready shape and original execution proof. The Bridge
also composes proof admission with the Store's actual `MaxRequestBytes` capacity,
including the complete stored envelope needed to release Uses after reconstruction.
Use and publication grants apply the same transport and durable-capacity checks
before handing responsibility to the Runtime. Each Realm
also reserves encoded bytes for its complete pending and reconnect projections;
ready executions retain that reservation until their original release. An
admission cannot turn a pending backlog into an oversized response.
A route grant carries the Host route ID and the original Use. The Host resolves
that ID for its original sender and receiver Uses and returns the event contract.
The SDK compares it with the listener's event before accepting the Use.
The Bridge checks the validation envelope's size before allocating the route.

A browser control request sends one `ReadyReport.objects` entry per prepared
object. Each entry contains its exact `object` reference. Point entries require
`metadataJson`, including the string `"null"` for JSON null. Service and event
entries omit it. Grants carry only the object references.

Setup can produce additional contributions and metadata that the Host cannot
predict before execution. An oversized Ready report is refused before
publication, and the Runtime closes that prepared execution with its original
proof. Exit diagnostics remain on the local Exit; release evidence contains only
the original identity, covered instances and confirmed release. Proof delivery
uses individual bounded messages, including after reconnect, rather than an
unbounded aggregate of pending proofs.
