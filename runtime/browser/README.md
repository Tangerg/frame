# Browser Host adapter

The Go Host owns installation, contribution membership and binding selection. The
Bridge authenticates a Realm, hands it approved executions and Uses, and settles
each one in the Host's SQLite Store once its exit is stated. The browser owns
JavaScript objects and their work, and it alone can state that they are gone; see
the [Browser Realm runtime](../typescript/src/browser/README.md) for the client
side.

## Connect a Host

Construct the Host with its SQLite authority, pass it and a `ModuleSource` (one
immutable artifact per approved unit) to `NewBridge`, and register the Bridge as
the `browser-js` driver. `Points` lists the Point contracts a Realm may read; the
Host supplies their membership. `PublicConfiguration` chooses which installation
data reaches JavaScript. `RemoteSource` binds a Portable transport to an approved
import and returns its token. The Bridge admits Setup only from its own Host. Go
sees a browser export as an `Object`: the ID under which its Runtime keeps the
value.

Create an operation ID and random resume token before `OpenRealm`; SQLite keeps
the Realm mapping and a credential verifier, so replay resolves a lost
acknowledgement. A sealed Realm admits cleanup only. Host reconstruction seals
every Realm of the earlier Host and rotates the signing key; `ResumeRealm` then
issues the credential with which such a Realm states the exits it still owes.
Trusted in-process composition can read `Credentials`; the HTTP `Handler` exposes
only the control API.

## Wire contracts

`Handler` accepts authenticated POST `{protocol,method,input}` envelopes. Both
peers are built from one protocol, and a request of any other is refused before
its input is read. The application owns TLS, origin policy and bootstrap
authentication; keep the bearer credential out of configuration, URLs and logs,
and pass `Credentials.maxMessageBytes` to the Realm transport.

`value.DecodeValue` admits the whole wire shape (presence, nullability, unknown
members, lengths, integer bounds, enums) before custom decoders run and leaves
the destination untouched on refusal. Encoding, identity, evidence and capacity
share deterministic JSON. `WriteControlProtocol` derives both peers' protocol
identity from method schemas, mutation semantics, problem codes and envelopes.

`WriteTypeScriptTypes` derives fields and omission from Go declarations: custom
codecs expose `JSONSchemaModel`, string enums a value-receiver `JSONSchemaEnum`,
64-bit integers use `JSONNumber` and integers up to 32 bits JavaScript numbers.
Cycles in codec models, unsupported types and colliding names fail before output.
`WriteTypeScriptHTTP` takes the operation declarations the Go handlers use;
`httpRequest(name, input)` captures and validates input once and builds the GET
query or POST body, while the operation fixes path, method, status and decoder.
A JSON null result stays distinct from a void acknowledgement.

## Control methods

A message names what the other side already holds and copies none of its facts.
`LocalPlan.executionId` names one preparation of a Unit, `unit.source` the
installed Unit and `configurationJson` its public projection. Each import slot
holds the ID of an object that this Runtime prepared, a remote source with its
token, or the contract of an accepted absence. The Host prepares providers before
consumers.

A request succeeds or fails with a problem code. A refusal is final. After any
other failure the Runtime can repeat the request, which then answers with what
the first copy did or takes effect once.

- **`Poll`** returns everything that is left to do, not a log: approved plans
  that nobody has reported ready, fences whose exit is owed, and `sealed` once
  the Realm admits only cleanup. A reconnecting Runtime needs nothing else.
- **`Admit`** hands one execution or Use to its Runtime. The Runtime runs nothing
  there before the acknowledgement and owes the exit after it. The Host alone
  settles a scope that no Runtime was admitted to.
- **`Ready`** names the object behind every declared export, with `metadataJson`
  for each Point, including `"null"`. The Host checks the set, decodes the
  metadata, revalidates the execution and publishes.
- **`Publish`** adds a member to a Point that the Unit declares. **`Snapshot`** and
  **`Acquire`** choose what to use.
- **`Withdraw`** ends a `Publish` or `Acquire` and what it created.
- **`Prove`** states an exit.

`ActivateUnit(ctx, token, root)` prepares a Unit for the application and names the
execution, which can own Uses. `AcquirePlan` borrows what the application planned
for the Realm, under a command that the Realm's Runtime issued. Both check the
root's driver before dispatching setup; the Host rechecks the selection at handoff.

### Commands

A copy of a request can arrive long after its reply, over another connection, when
what it created is already gone. `Publish` and `Acquire` therefore carry a
`CommandID` from the Runtime. The Bridge alone decides whether a command can still
create something:

- What a command created, or why it was refused, stays its answer. Every copy
  learns it and none creates anything again. After any other failure the next copy
  makes another attempt.
- `Withdraw` ends a command for good, along with an attempt in progress. The
  command may not have arrived yet. After the acknowledgement nothing is left of
  it and nothing comes of it.
- A command is one turn of a slot. The Runtime gives a slot its next turn once it
  will neither repeat nor withdraw the last one, and the Bridge refuses copies of
  every earlier turn with `ErrStaleBinding`. It remembers one command per slot, so
  its memory follows the commands that are open at once and not their history.

One Runtime issues all commands of a Realm.

## Snapshots and Uses

`Snapshot` reads the requested Points in one consistent view: `Reads` names the
membership revision of each Point and `Candidates` its publications. It reserves
nothing and leaves nothing to close. An `Acquire` repeats the `Reads` its choice
was made from and names the selected publications. Once any of those Points has
moved, including one that contributed no selection, the Host refuses the whole
choice with `ErrStaleBinding`; read again and choose under a new command.

An `AcquiredUse` names the Use and its objects in selection order. The name alone
permits nothing: a Runtime touches the objects once it is admitted to the Use. The
owner is an execution or the Use it is delegated through, and the owner's exit
ends it. A provider withdrawn from its Points stays for the Uses that hold it.
`Route` names the Use that carries a native event between two of its members.
Durable business records restore through `Host.AcquireRecord`.

## Exit and limits

`SealRealm` fences one Realm. Caller cancellation leaves the session retryable. A
fence asks for the exit of exactly the execution or Use it names, and only that
Runtime's statement or the witnessed destruction of its document settles it.
`Prove` names the `ExitScope` that has exited. A scope exits once, so its name
identifies the proof and stating it again changes nothing. A Use's exit covers the
Uses delegated through it, and an execution's exit covers all its Uses and
published objects. The Bridge acknowledges after durable release.

A host owning the environment can use `OpenDocument` and call
`Document.Destroyed` after witnessing its destruction. The handle settles its
own Realm, and Bridge startup finishes witnessed exits left by an earlier Host.
Navigation, socket loss and missed heartbeats leave the execution outstanding.
`Bridge.Retained` reports each outstanding execution or Use as its `ExitScope`
with the releases it protects. Compare it with `Poll.Fences` for the same Realm.
The scope keeps its name across Host reconstruction. It grants no authority.

| Limit | Bounds |
| --- | --- |
| `MaxRealms` | Resident Realms; an empty sealed Realm frees its slot but can still clean up |
| `MaxPending` | Executions of all Realms whose exit is not settled |
| `MaxMessageBytes` | Control envelopes; a plan or Use is accepted only while the whole projection of its Realm still fits one |
| SQLite `MaxRequestBytes` | The approval stored for each execution and Use |

An oversized Ready is refused before publication, and the Runtime closes that
execution and states its exit.
