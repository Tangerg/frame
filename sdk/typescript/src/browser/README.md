# Browser Realm SDK

`@frame/sdk/browser` executes immutable Host-approved LocalPlans. The Go Host owns
installation state, public contribution membership, exact binding selection,
public event routing, and admission. The Browser Runtime owns the resulting
JavaScript objects, admitted work, resource dependencies, and release evidence.
It does not contain another catalog, resolver, package manager.

Only a Host-approved `absent` import supplies `undefined` to an optional slot.
Each slot carries one of `{slot, local}`, `{slot, remote}` or `{slot, absent}`.
The remote adapter receives the selected `RemoteImport` with its exact `source`
and `token`.
The adapter must return a non-null implementation for every selected
provider, including an optional slot whose provider is present. Missing remote
implementations are refused before consumer setup; adapter failure cannot turn
the Host's selected provider into another absence decision.

## Browser author projects

The document and image author projects import `connectAuthor` from
`@frame/sdk/browser/author`. Pass the bootstrap and the generated author Host
protocol to open a connection. The connection owns application requests, queries,
the control pump and Realm cleanup. Capture the execution returned by
`const execution = await client.activate(unit)` and use
`client.query(execution, query)` to address it across later preparations. Use `client.request(protocol.httpRequest(name, input))`
for application operations and await `client.close()` to seal the original Realm
and join its work.

## Control and execution

A trusted application creates a Realm session through its Host integration. The
session supplies an authority identity, Realm identity, and credential. Keep that
credential in the bootstrap control adapter rather than exposing it to units.
The SDK transport validates successful replies and problem bodies with Go-generated
decoders before accepting them. A malformed mutation acknowledgement remains
`outcome_unknown`; a malformed observation reports `unavailable`. A void
acknowledgement must carry JSON null on the wire.

Ready and withdrawal return `DecisionResult`, which carries no publication
identity. Dynamic publication and its observation return `PublicationResult`.
Only acceptance carries the exact publication; a refusal or unknown decision
cannot carry it, and acceptance cannot carry a problem. A contradictory reply
cannot release an object or overwrite its original publication outcome.

The control endpoint must use HTTPS or HTTP to a loopback host, following W3C
Secure Contexts. The artifact adapter supplies bounded bytes. The session
hashes their captured content before importing those exact bytes, using the
digest in the Host-approved plan. See the ESM module contract below.

```ts
import { connectRealm } from "@frame/sdk/browser";

const session = connectRealm({
  authority: bootstrap.authority,
  realm: bootstrap.realm,
  transport: {
    endpoint: bootstrap.endpoint,
    credential: bootstrap.credential,
    maximumMessageBytes: bootstrap.maxMessageBytes,
  },
  modules: { maximumBytes: maximumModuleBytes },
  proofCapacity,
  intervalMilliseconds: pollInterval,
  preparationCapacity,
  remote: openApprovedImport,
  seal: sealOriginalRealm,
  onError: reportControlFailure,
});
```

The session starts one poller. Each pending Host plan reserves its original
execution before preparation. The capacity bound leaves excess plans at the
Host for the next poll. Proofs wake their own delivery while a poll waits.
Use `session.synchronize()` to join a poll and `session.flushProofs()` to join
delivery. A diagnostic observer that fails stops the poller.

Pass replacement credentials to `session.reconnect(transport)`. The Host
revalidates the original Realm and its live executions. A new authority epoch
admits cleanup only. The session retires displaced and rejected transports.
A late response from a superseded transport cannot schedule an execution or
change which transport owns the next request. A Use retains its original
objects across a disconnected interval and rechecks admission for each borrow.

`await session.close()` joins the supplied Host seal and local retirement before
releasing its transports. Local retirement stops polling and joins preparations,
resource release and proof acknowledgements. A failed seal keeps the original
control channel available for cleanup. Hosts that rotate credentials can supply
`resume` to obtain a fresh transport for the original Realm on a close retry.
Concurrent closes share one attempt. After acknowledgement, further closes
reuse its result without requesting credentials or sealing the Host again.
Reload the page after close succeeds.

`prepare(plan)` reserves one original execution and proof slot before sending
`admitPlan`. Only an `admitted` response permits loading code. An uncertain reply
retains that original admission; ordinary errors, including an authentication
failure, cannot be interpreted as proof that the Host never admitted it. A later
`cleanupRequired` response joins the original exit without running setup.
`notAdmitted` or `settled` releases the unstarted reservation using the Host's
original settlement, without manufacturing a competing browser proof. Runtime
closure joins and resolves pending admissions before reporting release.

A slot may reference a provider prepared by another execution in the same
Realm. The consumer Lifetime protects that provider. Each producing execution
owns its live objects by export name. A Use pins each approved object and checks
its original object ID before dispatch, including when several executions export
the same name. The Runtime checks the entire module declaration before opening
the first remote adapter.
Module loading, remote import preparation and unit setup run under that unit's
Lifetime. Closing an execution joins those callbacks before releasing the unit's
resources, including a late result that arrives after cancellation.

`accept(grant)` validates a Use obtained from the Host. `acquire(request)` requests
one using a captured snapshot and consumer selections. Retrying an unknown
acquisition uses the original `operationId`, input, resource owner, and Host Use.
The grant carries that original operation ID and its delegated parent. Both
entrances share one admission, including concurrent calls and an unknown
acknowledgement. Closing a parent ends its delegated control observations and
joins the original local work before emitting the parent proof. That proof
covers Host grants that never materialized locally. A terminal Use remains
observable until proof acknowledgement; afterward, a historical receipt must
pass current Host validation before it can materialize any local object.
Released Uses cannot be restarted by replaying a receipt or switching entrances.
Event routing captures the complete grant before Host validation. Changes to the
caller's object while validation is pending cannot replace the Use that the
approved route will materialize.
`select` is a pure consumer metadata policy helper; the Host still admits its
result. `Use.with` accesses approved native objects locally without per-call RPC.

Create the Snapshot operation identity before dispatch and retain the request
while its outcome is unknown:

```ts
const capture = {
  operationId: crypto.randomUUID(),
  points: [previews.ref.name],
};
const snapshot = await session.snapshot(capture);
```

Retry `session.snapshot(capture)` with that same request after a lost response;
the Host returns the original capture rather than allocating another lease.
Close a discarded or read-only selection with
`session.closeSnapshot(capture.operationId)`, including when the reply containing
`snapshot.id` was lost. A close acknowledged before a delayed capture prevents
that capture from starting. An admitted `acquire` consumes the original lease,
including a failed selection; retry the acquisition's operation ID to recover
the same grant or refusal. Replaying a consumed or closed Snapshot returns
`closed`; only an explicitly new capture may select again. Closing the Snapshot
afterward is idempotent and leaves accepted Uses and release proofs with their
original owners. Preserve both errors when selection and cleanup fail.
`isControlRefusal(error)` identifies a call's definitive refusal categories.
A first-dispatch Snapshot refusal creates no lease to close. After an unavailable
or unknown response, retain the original identity for retry or explicit close:
a later refused call cannot rule out acceptance of an earlier dispatch. Runtime
applies the same rule to each original pending acquisition.
Both `acquire` and `accept` retain their original admission after a temporary
validation failure. Once `acquire` receives its grant, a retry validates that
same grant. If the Host confirms that the grant is closed or stale, the Runtime
releases the provisional reservation. The parent or execution still owns cleanup
for any Host grant that never became a local Use.

`route` accepts an exact Host-approved native Event route. Dispatch preserves the
actual payload object in the Realm. Changing public subscriptions or acquiring
new routes requires Host admission. Private module and DOM events need no public
framework declaration.

## Publication and exit

Ready acknowledges preparation; it never becomes a local Active or Published
permission flag. A valid Host Use may access the original staged object when a
Ready or publication acknowledgement was lost. Ready retries preserve the exact
report and operation identity without running setup again.
A first-dispatch Ready refusal, including a complete message capacity refusal,
closes the prepared execution. After an unknown acknowledgement, later transport
refusals retain the original report and objects for retry. Only a terminal Ready
decision or the original execution's close can settle that earlier uncertainty.

`session.publish(execution, point, key, metadata, value)` creates a contribution
on the one instance approved by the plan. Its Point must be declared by that unit.
Unknown acknowledgement retains its original operation and object. `observe`
queries that operation. `withdraw` uses the same operation ID to request the Host membership change; existing
Uses continue to protect the actual object until they release. A released
publication produces its own proof with `publicationOperationId` after that withdrawal is confirmed,
without releasing its parent execution. Closing the execution instead covers
all of its original objects, including accepted and uncertain dynamic
publications. Sealing the execution ends an outstanding local publication
observation while the original execution proof settles the Host side.

A complete `rejected` decision proves that its publication or withdrawal call
made no membership change. Publication refusal releases the staged object.
Withdrawal addresses the original publication directly; it has no separate
operation identity or receipt journal. Retrying `withdraw()` observes or performs
the same idempotent removal at the Host, including after a cancellation or lost
response. Publication observations cannot reverse a confirmed decision. Request
cancellation before the Host's synchronous mutation is a known refusal, not a
permanently unknown command.
When the original publication has no confirmed identity, `withdraw()` returns
its captured publication decision and diagnostics without sending a removal.
A malformed withdrawal acknowledgement retains that identity for the next retry.

Only terminal release enters the bounded bootstrap proof outbox. Proof delivery
reuses the same immutable proof identity and payload after acknowledgement loss.
The current authenticated transport may carry original-epoch evidence during
cleanup-only recovery. An execution proof covers its owned objects and pending
admissions; it never releases another execution's resources.
Reconnect revalidates the bounded execution projection; the outbox then delivers
each pending proof separately. A replacement channel starts its own delivery
attempt immediately, even when the retired transport has not answered, and cancels
the obsolete delivery attempt. Both attempts carry the same immutable proof; the first valid acknowledgement advances
that proof once. A late result cannot reverse its acknowledgement or affect a
different proof. The session joins dispatched HTTP requests before reporting
release. Failure diagnostics stay on the local Exit. Use the Host's
`maxMessageBytes` for the transport budget.

## ESM modules

Create one session for the actual JavaScript Realm and reuse it across plans.
A `modules: { maximumBytes }` source reads bounded same-origin artifact bytes.
For authenticated storage, provide `modules(unit, signal)` returning a
`ModuleLease` with the captured bytes and its resource closure capability.
The SDK captures those bytes once, checks
their SHA-256 digest against the approved plan, and constructs the evaluation
data URL from that exact capture. A lease supplies neither a trusted digest nor
a separately fetched import URL. Serve standalone or bundled ESM: relative
module imports cannot resolve against a data URL. Browser CSP must permit these
approved data-module imports.
A lease's original close method and closure promise are captured once with the
original receiver; later property replacement cannot redirect release or conceal
the original endpoint's termination.
A module lease's `close` receives a late-release confirmation handle for an
unconfirmed close.

`load` expects a default Frame unit declaration. `evaluate` lets a consumer adapt
its own module authoring format without synthesizing a LocalPlan. The exact Host
plan remains the only authority for executable units and public contracts.

ESM evaluation belongs to the actual Realm and cannot be cancelled or unloaded.
A retiring execution stops observing evaluation, closes its resource lease, and
refuses late exports. The evaluation promise remains in the Realm cache. An
identical byte sequence has one native evaluation identity across artifact
aliases; its leases share that identity and a retired alias cannot revive it. An
evaluated installation cannot change release or authority in place; a retired or
failed module cannot be restarted by deleting a promise or appending a URL query.
A controlled Realm replacement is required.

Native JavaScript is trusted application code, not an isolation boundary. An
iframe, worker, or other isolated runtime must supply its own execution driver
and explicit portable contracts; changing the renderer does not create a sandbox.

Run `npm run check` from the monorepo root. Its required
test command launches Node with `--expose-gc`: the retention regression keeps
terminal execution, Use, Exit, publication, and event-route handles alive while
verifying that their Runtime and native payloads can be collected. The test
fails if explicit garbage collection is unavailable.

A Runtime serializes grant requests on each control channel so an HTTP/1.1 connection remains available for preparation and other calls. Use `acquireFrom` when the application selects the grant through its own endpoint. The control pump waits for a plan, a fence, or the bounded idle reply. Explicit synchronization reads the current projection immediately.
