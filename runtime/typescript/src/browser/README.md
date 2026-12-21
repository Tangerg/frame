# Browser Realm runtime

`@frame/runtime/browser` executes immutable Host-approved LocalPlans. The Go Host owns
installation state, contribution membership, binding selection, event routing and
admission. The Runtime owns the resulting JavaScript objects, admitted work,
resource dependencies and release evidence; it has no catalog, resolver or
package manager of its own.

Native JavaScript is trusted application code, not an isolation boundary. An
iframe, worker or other isolated runtime needs its own execution driver and
portable contracts.

## Author projects

Author projects import `connectAuthor` from `@frame/runtime/browser/author` and pass
the bootstrap and the generated author Host protocol. The connection owns
requests, queries, the control pump and Realm cleanup:

- `const execution = await client.activate(unit)` and
  `client.query(execution, query)` address an execution across preparations.
- `client.request(protocol.httpRequest(name, input))` runs application operations.
- `await client.close()` seals the Realm and joins its work.

## Sessions

A trusted application creates a Realm session through its Host integration. Keep
the credential in the bootstrap control adapter, never in units. The control
endpoint must be HTTPS or loopback HTTP. `realm` is an opaque `RealmID` string
that stays the same when the Host advances `authority.epoch`.

```ts
import { connectRealm } from "@frame/runtime/browser";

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
  preparationCapacity,
  remote: openApprovedImport,
  seal: sealOriginalRealm,
  onError: reportControlFailure,
});
```

- One poller reserves each pending plan's execution before preparation; excess
  plans wait at the Host. The Host holds each poll until its projection gains a
  plan or fence the Realm has not read, so an idle Realm issues no requests;
  a freed preparation slot reads the deferred plans again. A failed poll retries
  with backoff. `session.synchronize()` joins a poll and `session.flushProofs()`
  joins proof delivery. A failing `onError` stops polling.
- `session.reconnect(transport)` asks the Host to revalidate the Realm and its
  live executions. A new authority epoch admits cleanup only. A later reconnect
  supersedes an outstanding one, including when an abort handler starts it.
  The superseded observation rejects with `unavailable`. A retired transport
  cannot schedule work or reopen a closed Runtime.
- `await session.close()` joins the Host seal and local retirement. A failed seal
  keeps the channel for cleanup; `resume` supplies fresh credentials for a retry.
  Concurrent closes share one attempt. Reload the page afterwards.

Replies are checked with Go-generated decoders. A malformed mutation
acknowledgement is `outcome_unknown` and a malformed observation `unavailable`.
`isControlRefusal(error)` identifies a definitive refusal of this call by the
transport or Host. An SDK error from local work carries no such evidence.
After an unavailable or unknown response, keep the operation identity and
retry it. A later refusal cannot rule out acceptance of the earlier dispatch.

## Preparation and imports

`prepare(plan)` reserves an execution and proof slot before `admitPlan`. Only
`admitted` permits loading code; `cleanupRequired` joins the exit without setup;
`notAdmitted` and `settled` release the reservation using the Host's settlement.
An uncertain reply keeps the admission.

Each import slot is `{slot, local}`, `{slot, remote}` or `{slot, absent}`; only
`absent` supplies `undefined`. The `remote` adapter receives the selected
`RemoteImport` (`source`, `token`) and must return an implementation for every
selected provider. The Runtime checks the whole module declaration before the
first remote adapter opens. Module loading, remote imports and setup run under
the unit's Lifetime, and closing an execution joins them.

A slot may use a provider prepared by another execution in the same Realm; the
consumer Lifetime protects it. A Use pins each approved object and checks its
object ID before dispatch.

## Uses, snapshots and routes

`accept(grant)` validates a Host-issued Use; `acquire(request)` requests one from
a captured snapshot and consumer selections. Both share one admission keyed by
the original `operationId`; retrying an unknown acquisition reuses that identity.
Closing a parent ends its delegated observations and emits a proof covering
grants that never materialized. A released Use cannot be revived by replay.
`select` is a pure metadata helper; `Use.with` reaches approved objects locally.
`acquireFrom` lets the application obtain the grant through its own endpoint.

Create the snapshot identity before dispatch and keep the request while its
outcome is unknown:

```ts
const capture = {
  operationId: crypto.randomUUID(),
  points: [previews.ref.name],
};
const snapshot = await session.snapshot(capture);
```

Retrying returns the original capture. Close an unused selection with
`session.closeSnapshot(capture.operationId)`, even if the reply was lost. An
admitted `acquire` consumes the lease, including a failed selection; replaying a
consumed or closed snapshot returns `closed`.

`route` accepts an exact Host-approved Event route and delivers the actual
payload object. New routes need Host admission.

## Publication and exit

Ready acknowledges preparation and retries keep the exact report. A first-dispatch
Ready refusal closes the execution; after an unknown acknowledgement only a
terminal decision or the execution's close settles it.

`session.publish(execution, point, key, metadata, value)` adds a contribution on
the plan's instance for a Point the unit declares. `observe` queries the
operation and `withdraw` removes the membership idempotently; existing Uses keep
the object until they release. A complete `rejected` decision proves no change.
A released publication emits its own proof with `publicationOperationId`;
closing the execution covers all its objects instead.

Only terminal release enters the bounded proof outbox. Delivery reuses the same
immutable proof after acknowledgement loss, and the first valid acknowledgement
advances it once. A replacement transport starts its own delivery immediately.
An execution proof never releases another execution's resources.

## ESM modules

Reuse one session per JavaScript Realm. `modules: { maximumBytes }` reads bounded
same-origin artifacts; for authenticated storage, `modules(unit, signal)` returns
a `ModuleLease` with captured bytes and a close capability. The runtime hashes the
captured bytes against the plan digest and imports exactly those bytes through a
Blob URL. A Realm that cannot import Blob modules, such as Node, receives a data
URL. Serve standalone or bundled ESM and allow `blob:` module scripts in CSP.

`load` expects a default Frame unit declaration; `evaluate` adapts another
authoring format. ESM evaluation cannot be cancelled or unloaded: a retiring
execution stops observing it and refuses late exports. Identical bytes share one
evaluation across aliases, and replacing a failed module requires a new Realm.

## Checks

Run `npm run check` from the repository root. Its test command uses
`--expose-gc` to prove that terminal handles do not retain Runtime objects.
