# Browser Host adapter

The Go Host owns installation, contribution membership, binding selection and
event routes. The Bridge authenticates a Realm and registers each execution and
its release evidence with the Host's SQLite Store. The browser owns JavaScript
objects, their work and exit proofs; see the
[Browser Realm runtime](../typescript/src/browser/README.md) for the client side.

## Connect a Host

Construct the Host with its SQLite authority, pass it and a `ModuleSource` (one
immutable artifact per approved unit) to `NewBridge`, and register the Bridge as
the `browser-js` driver. `Points` lists the Point contracts a Realm may read; the
Host supplies their membership. `PublicConfiguration` chooses which installation
data reaches JavaScript. `RemoteSource` binds a Portable transport to an approved
import. The Bridge admits Setup only from its own Host and validates each browser
`Object` against its instance, export and contract.

Create an operation ID and random resume token before `OpenRealm`; SQLite keeps
the Realm mapping and a credential verifier, so replay resolves a lost
acknowledgement. A sealed Realm admits cleanup only, and Host reconstruction
seals every Realm of the earlier Host. Trusted in-process composition can read
`Credentials`; the HTTP `Handler` exposes only the control API. Host
reconstruction rotates the authority epoch and signing key; `ResumeRealm`
delivers old proofs on the cleanup channel.

## Wire contracts

`Handler` accepts authenticated POST `{method,input}` envelopes. The application
owns TLS, origin policy and bootstrap authentication; keep the bearer credential
out of configuration, URLs and logs, and pass `Credentials.maxMessageBytes` to
the Realm transport.

`value.DecodeValue` admits the whole wire shape (presence, nullability, unknown
members, lengths, integer bounds, enums) before custom decoders run and leaves
the destination untouched on refusal. Encoding, identity, evidence and capacity
share deterministic JSON. `WriteControlProtocol` derives both peers' protocol
identity from method schemas, mutation semantics, errors and envelope limits.

`WriteTypeScriptTypes` derives fields and omission from Go declarations: custom
codecs expose `JSONSchemaModel`, string enums a value-receiver `JSONSchemaEnum`,
64-bit integers use `JSONNumber` and integers up to 32 bits JavaScript numbers.
Cycles in codec models, unsupported types and colliding names fail before output.
`WriteTypeScriptHTTP` takes the operation declarations the Go handlers use;
`httpRequest(name, input)` captures and validates input once and builds the GET
query or POST body, while the operation fixes path, method, status and decoder.
A JSON null result stays distinct from a void acknowledgement.

## Plans and publication

The Host prepares providers before consumers. `LocalPlan.execution` names the
instance and generation, `unit.source` the installed Unit and
`configurationJson` the public projection. Each slot holds a local export, a
remote source and token, or explicit absence.

- **Approval and `Poll`.** The Bridge retains the execution before persistence;
  Poll exposes pending plans and fences once approval commits, and `sealed` once
  the Realm admits only cleanup. A reconnecting Runtime needs nothing else. A
  definite refusal frees the reservation; an uncertain one settles through
  `SettleAttempt`.
- **`AdmitPlan`.** Makes the Runtime the owner of the execution's exit before it
  runs anything. Only an acknowledgement permits loading. A lost reply can be
  asked again; a refused Runtime states the exit of what it prepared.
- **`Ready`.** The Host verifies identities and declarations before decoding
  metadata (`metadataJson` on Points, including `"null"`), revalidates the
  execution and publishes. An accepted report replays after retirement.
- **Dynamic publication.** Ready and publication decode wire metadata through
  `Host.PrepareMetadata`; interrupted decoding never publishes or replays an
  empty success. They return `DecisionResult` or `PublicationResult`.

`ActivateUnit(ctx, token, root)` and `AcquirePlan` check the root's driver before
dispatching setup; the Host rechecks the selection at handoff.

## Snapshots, Uses and receipts

`Snapshot` reads the requested Points in one consistent view: `Reads` names the
membership revision of each Point and `Candidates` its publications. It reserves
nothing and leaves nothing to close. An `Acquire` repeats the `Reads` its choice
was made from and names the selected publications. Once any of those Points has
moved, including one that contributed no selection, the Host refuses the whole
choice with `ErrStaleBinding`; read again and choose under a new operation ID.
Replaying an admitted `Acquire` returns its original grant or refusal.

Root Uses belong to the Realm application's Lifetime. A child inherits its
parent's execution, so providers retire without borrowing their own objects. The
Bridge persists approval before returning a grant; materializing it again needs
current Host validation. Durable business records restore through
`Host.AcquireRecord`.

SQLite owns receipt delivery: replay keeps the accepted result, and receipts
refuse contradictory results, foreign identities and stored tokens.

## Retirement and limits

`SealRealm` fences one Realm. Caller cancellation leaves the session retryable.
An admitted execution needs its owner's proof or witnessed destruction of its
document; the Host settles unadmitted plans itself. `Prove` names the execution
or Use that has exited. A scope exits once, so its name identifies the proof and
stating it again changes nothing. A Use's exit covers the Uses delegated through
it, and an execution's exit covers all its Uses and published objects. The Bridge
acknowledges after durable release.

A host owning the environment can use `OpenDocument` and call
`Document.Destroyed` after witnessing its destruction. The handle settles its
own Realm, and Bridge startup finishes witnessed exits left by an earlier Host.
Navigation, socket loss and missed heartbeats leave the execution outstanding.
`Bridge.Retained` reports each outstanding execution or Use with its protected
releases and its original `ScopeRef`. Compare it with `Poll.Fences` for the
same Realm. The reference survives the last Use and Host reconstruction.
It grants no authority. A fence requests cleanup, and only exit evidence
can discharge the obligation.

| Limit | Bounds |
| --- | --- |
| `MaxRealms`, `MaxPending` | Resident Realms, and pending executions or active operation identities; an empty sealed Realm frees its slot but can still clean up |
| Host `Limits.MaxEventRoutes` | Native and browser routes together |
| SQLite `MaxRealmHistoryBytes` | Credential and receipt history; operations reserve their maximum receipt first, and exhaustion still allows observation, cleanup, withdrawal and exit |
| `MaxMessageBytes`, SQLite `MaxRequestBytes` | Control and storage envelopes; plan, Ready and proof sizes are checked before accepting responsibility |

An oversized Ready fails before publication and the Runtime closes that execution
with its proof.
