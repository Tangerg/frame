# Browser Host adapter

The Go Host owns installation, contribution membership, binding selection and public event routes.
The Bridge authenticates a Realm and registers the original execution and its release evidence with
the Host's SQLite Store. The browser owns JavaScript objects, their work and their exit proofs.
For session setup, ESM loading, grant use, proof delivery and client retries, see the
[Browser Realm SDK](../../typescript/src/browser/README.md).

## Connect a Host

Construct the Host with its SQLite authority, pass that Host and its module source to `NewBridge`,
and register the Bridge as its `browser-js` driver. `ModuleSource` identifies one immutable
artifact per approved unit. Configure Points with unique names and valid Point references.
A Snapshot selects those contracts by name. Their current memberships come from the Host.

`PublicConfiguration` explicitly chooses which installation data can reach JavaScript.
`RemoteSource` binds a Portable transport to an approved import and registers it with the original
Setup. The Bridge admits Setup only from its own Host. It validates each browser `Object` against
its instance, export and contract. Realms can share a semantic contract registration while their
native values retain their own runtime types and stay in their original Realm.

Create an operation ID and random resume token before `OpenRealm`. SQLite retains the mapping to
the original Realm and a credential verifier. Replay resolves a lost acknowledgement, including
an uncertain registration whose slot the Bridge still holds. A sealed or reconstructed Realm
admits cleanup only. Trusted in-process composition can read `Credentials`. The HTTP `Handler`
exposes only the control API. Storage and cancellation errors retain their causes. An absent or
mismatched credential produces an authentication refusal.

Realm ID and epoch are independently encoded. Authentication and the bounded `HostRealm` affinity
derive from that tuple. The credential bound follows the component and signature sizes.
Host reconstruction rotates the authority epoch and signing key. Use `ResumeRealm` to deliver
old proofs on the cleanup channel. Use fresh development state when the identity format changes.

## Wire contracts

`Handler` accepts authenticated POST envelopes containing `{method,input}`. The application owns
TLS, origin policy and bootstrap authentication. Keep the Realm bearer credential out of unit
configuration, artifact URLs and logs. Pass `Credentials.maxMessageBytes` to the SDK transport.

`value.DecodeValue` admits the entire wire shape before any custom decoder runs. It checks field
presence, nullability, unknown members, array lengths, integer bounds and enum membership.
Send explicit empty collections where allowed. A refused decode preserves its destination.
Control encoding, identity, durable evidence and capacity use the same deterministic JSON rules,
including empty collections and string escaping. `WriteControlProtocol` derives both peers'
protocol identity from method schemas, mutation semantics, public errors and shared envelope limits.

`WriteTypeScriptTypes` derives fields and omission from the Go declarations. Custom codecs expose
`JSONSchemaModel`. `value.AllowsNull` determines nullability. String enums use a value-receiver
`JSONSchemaEnum` with distinct UTF-8 members and a nonempty vocabulary. Composed models
intersect their constraints. Map keys require plain string encoding. Native-width and 64-bit integers use
the SDK's exact `JSONNumber`. Fixed-width integers up to 32 bits use JavaScript numbers.
Recursive structs retain their named references. Cyclic codec-model declarations, unsupported types
and colliding projected names fail before output is published.

`WriteTypeScriptHTTP` takes the same operation declarations as the application's Go handlers.
The generated `httpRequest(name, input)` captures the fields once, validates them, and constructs
the GET query or POST body from that capture. The operation fixes its path, method, success status
and reply decoder. A JSON null result stays distinct from a void acknowledgement. The generated
input and output types derive from the operation's predicates. `decodeProtocolValue` uses the Go
wire models, including own dense array elements, for control values received directly from adapters.

## Plan admission and publication

The Host prepares providers before consumers. `LocalPlan.execution` names the instance and
generation. The field `unit.source` identifies its installed Unit. `configurationJson` is the public
projection. Each slot fixes a local export, a remote source and token, or an explicit absence.
`export.instanceId` identifies the producing execution.

- **Approval and `Poll`**. The Bridge retains the execution before persistence. Poll exposes
  complete pending plans and fences once approval commits. Close, sealing and admission join the
  same approval. A definite refusal frees the reservation. An uncertain approval settles the
  original request through `SettleAttempt`.
- **`AdmitPlan`**. The Runtime reserves the execution and proof capacity before asking to prepare
  it. Only `admitted` permits loading. `cleanupRequired` permits the original proof. `notAdmitted`
  and `settled` release an unstarted reservation. A lost reply is resolved against the same plan.
- **`Ready`**. The Host verifies all returned identities and declarations before metadata decoding
  and publication. Each object has one entry. Points carry `metadataJson`, including `"null"`.
  Service and event entries omit it. The Bridge revalidates the execution after metadata
  preparation. An accepted report replays its original decision after retirement.
- **Dynamic publication**. The Host owns membership. Ready and publication consume the original
  wire metadata through `Host.PrepareMetadata`. Snapshots copy that captured value. Failed or
  interrupted decoding cannot publish or replay an empty success. Ready and withdrawal return
  `DecisionResult`. Publishing and observing return `PublicationResult`. Acceptance carries the
  original publication.

`ActivateUnit(ctx, token, root)` returns the execution prepared in the authenticated Realm.
`AcquirePlan` accepts a fresh declaration plan there. Both check the root's installed driver
before dispatching setup. The `framehost.BindingPlan` handle retains the original graph through
activation and storage waits. The Host rechecks its selection at handoff.

## Snapshots, Uses and receipts

Create `SnapshotRequest{OperationID, Points}` before dispatch. The operation ID also names the
Realm's lease. Reserve capacity before capturing candidate provenance. Concurrent requests and
lost-response retries observe one capture. Different Points under the same ID conflict. A
different Realm cannot observe or close that lease.

An admitted `Acquire` consumes the lease once, even if selection fails. Replaying the acquisition
returns its grant or refusal. Replaying the consumed Snapshot returns `ErrClosed`. `CloseSnapshot`
accepts the caller-known ID, including before capture or after consumption. A close recorded first
prevents delayed capture. Closing or sealing discards pending leases and leaves accepted Uses with
their original owners. A racing close joins an unfinished reservation under its original identity.

The Realm application's Lifetime owns root Uses and outlives the opening request. A child inherits
its parent's execution through that exact Use, so providers can retire without owning a borrow of
their own objects. The Bridge persists approval before returning the grant. A grant retains its
operation, parent, execution and scope. Materializing it again requires current Host validation.
Restore durable business records at their owner through `Host.AcquireRecord`. A route records
the Host route ID and original Use. The Host resolves the sender, receiver and event contract.

The operation owns its grant, publication, refusal, Snapshot completion or failure. SQLite owns
receipt delivery. Replay of an uncertain archive keeps the accepted result. The receipt rejects
contradictory results, foreign identities and stored approval tokens. Only the signer derives
tokens. Failure categories are captured once for both the receipt and HTTP problem.

## Retirement and limits

`SealRealm` fences only that Realm. Reconnect seals on observed stale or closed authority. Caller
cancellation and unavailable admission leave the original session retryable. An admitted execution
requires its owner's proof or witnessed destruction of its exact document. The Host settles an
unadmitted plan with its own proof and retries interrupted persistence.

The original Lifetime allocates one `closeId`. The Bridge acknowledges it after durable release.
A Use proof fences the live descendant closure before joining admissions and settling protection,
including a child whose acknowledgement was lost. An execution proof covers that execution's Uses.
A publication proof identifies the publishing operation, Realm, execution and catalog membership.
The Bridge confirms withdrawal with the Host. Exact replay finishes interrupted settlement.
Reusing a close identity for a different scope conflicts.

A host that owns the actual environment can use `OpenDocument` and give the page only its
credentials. Call `Document.Destroyed` after witnessing destruction of that environment. A
reconstructed Bridge can finish committed destruction. The development host observes its child
process's Wait. The Chromium coordinator uses the original page's close acknowledgement.
Navigation, socket loss and missed heartbeats leave the execution outstanding. `Bridge.Retained`
lists the Realm, execution, Use and release identities still held.

- **`MaxRealms`, `MaxPending`**. Resident Realms, active operation identities across lookup,
  execution and archival retry, and pending Snapshot leases. An empty sealed Realm releases its
  slot. Its credential can still submit cleanup.
- **Host `Limits.MaxEventRoutes`**. Native and browser routes share the Host budget. The Bridge
  checks the route validation envelope before allocating a route.
- **SQLite `MaxRealmHistoryBytes`**. Durable credential and receipt history. Each new operation
  reserves its maximum receipt before side effects. Completion replaces it with the actual encoded
  reply. Exhaustion still permits original observations, accepted Snapshot cleanup, withdrawal and
  exit.
- **`MaxMessageBytes`, SQLite `MaxRequestBytes`**. Bound complete control and storage envelopes.
  Admission checks plan, Ready and proof sizes before accepting responsibility, and reserves space
  for the Realm's pending and reconnect projections until release.

Setup may return additional contributions. An oversized Ready fails before publication. The Runtime
closes that execution with its original proof. Each proof is sent as a bounded message. Failure
diagnostics stay on the local Exit.
