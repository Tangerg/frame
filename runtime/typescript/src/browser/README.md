# Browser Realm runtime

`@frame/runtime/browser` runs what a Go Host approved for one Realm. The Host owns
installation state, contribution membership, binding selection and admission. The
Runtime owns the resulting JavaScript objects, their work and dependencies, and
states each exit; it has no catalog, resolver or package manager of its own.

Native JavaScript is trusted application code, not an isolation boundary. An
iframe, worker or other isolated runtime needs its own execution driver and
portable contracts.

## Author projects

Author projects import `connectAuthor` from `@frame/runtime/browser/author` and pass
the bootstrap and the generated author Host protocol. The connection owns
requests, queries, the control pump and Realm cleanup:

- `const owner = await client.activate(unit)` prepares a unit and names the
  execution that did. `client.query(owner, query)` returns a task that calls the
  query within one Use of that owner.
- `client.request(protocol.httpRequest(name, input))` runs application operations.
- `await client.close()` seals the Realm and joins its work.

## Sessions

A trusted application creates a Realm session through its Host integration. Keep
the credential in the bootstrap control adapter, never in units. The control
endpoint must be HTTPS or loopback HTTP.

```ts
import { connectRealm } from "@frame/runtime/browser";

const session = connectRealm({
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

- One poller prepares at most `preparationCapacity` plans at a time; the rest wait
  at the Host. The Host holds each poll until its projection has something the
  Realm has not read, so an idle Realm sends almost nothing. A failed poll pauses
  the session, reaches `onError` and is retried with backoff. A failure of
  `onError` itself goes to the platform's `reportError`.
- Open one session per Realm; it numbers what the Realm asks its Host to create.
  The first projection names the Realm, and every later transport has to serve the
  same one. `session.reconnect(transport)` reads the projection through the new
  transport, which then takes over; after a failure the current one stays in
  charge. Executions and Uses the Host has fenced close. A sealed Realm, including
  every Realm an earlier Host opened, admits cleanup only. A later reconnect
  supersedes an outstanding one, which rejects with `unavailable`.
- `await session.close()` joins the Host seal and local retirement. A failed seal
  keeps the channel for cleanup; `resume` supplies a fresh transport for a retry.
  Concurrent closes share one attempt. Reload the page afterwards.

Replies are checked with Go-generated decoders. A malformed reply to a mutation is
`outcome_unknown` and a malformed observation `unavailable`. The Runtime settles
what a failed request left open at the Host. An application only decides whether to
ask again.

## Executions and Uses

Every execution and Use is one lifetime that the Runtime holds from its first
admission request until the Host has acknowledged its exit. Nothing runs in it
before the Host admits it. A refusal closes it and its exit is stated all the same.
An execution repeats an unanswered request; a Use closes after one.

- **Imports.** An import slot is `{slot, local}`, `{slot, remote}` or
  `{slot, absent}`; only `absent` supplies `undefined`. `local` is the ID of an
  object that this Realm provides, and its provider stays until the consumer has
  exited. `remote` goes to the adapter of that name, which returns the
  implementation. The Runtime checks the module's whole declaration before the
  first adapter opens.
- **Preparation.** Module loading, remote imports and setup run under the unit's
  Lifetime, and closing an execution joins them. A replaced transport interrupts
  neither: the one in charge afterwards reports the same result.
- **Uses.** `session.acquire(request)` asks the Host for a Use of what the
  application selected. `acquireFrom((command, signal) => …)` takes one that the
  application's own endpoint acquires with `AcquirePlan` under that command. Either
  one resolves with an open Use or leaves none: after a failure the Runtime has the
  Host withdraw the command, whether or not its request arrived. `Use.objects`
  lists what the Use borrows in selection order, `Use.with` reaches one object
  locally, and `Use.scope` names the Use as the owner of a delegated one. Closing a
  Use ends everything delegated through it.
- **Routes.** `route(grant, event, listener)` delivers a native event with its
  actual payload object for as long as the Use that the grant names is open.

`session.snapshot(points)` is a plain read that holds nothing at the Host, and
`select` a pure metadata helper. An acquisition repeats the reads its choice was
made from:

```ts
const snapshot = await session.snapshot([previews.ref]);
const use = await session.acquire({
  owner,
  reads: snapshot.reads,
  selections: [select(snapshot, previews, previewRule, choosePreview, decodePreviewMetadata)],
});
```

The Host refuses it with `stale_binding` once one of those Points has moved. After
any failure read again and choose anew.

## Publication and exit

`session.publication(executionId, point, name, { metadata, value })` provides one
more member of a Point the unit declares. `publish()` adds it; repeat that after an
unknown answer, while a refusal ends the object. `withdraw()` takes the member off
its Point and can be repeated as well. Once it resolves, no earlier `publish()` can
bring the member back; existing Uses keep the object until they release.

A release is the proof. It enters an outbox in the order of the releases, together
with the withdrawals of failed acquisitions, and leaves it once the Host
acknowledges it. `proofCapacity` bounds the outbox and also counts the scopes that
are still running. An execution's exit covers its Uses and every object it
provided. A replaced transport hands what is pending to its successor.
`session.flushProofs()` joins the delivery.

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
