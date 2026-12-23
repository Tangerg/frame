# Browser units

Package `browser` runs units in browser documents. A `Bridge` is the driver of
these units and the Host side of the control channel of every document. The
document runs the [TypeScript runtime](../typescript/src/browser/README.md). Each
document is one Realm.

## Set up

1. Create the Host with a [SQLite store](../sqlite/README.md), create the Bridge
   with `NewBridge` and register it as a driver.
2. Give the Bridge its sources. `ModuleSource` returns the path and digest of the
   module of an approved unit, which the application serves from its own origin.
   `RemoteSource` connects a portable import to a provider outside the document.
   `Points` lists what documents may read. `PublicConfiguration` returns the part
   of a configuration that a browser may see.
3. Mount `Bridge.Handler`. Authentication of the page, TLS and the origin policy
   are left to the application.
4. For each page choose an operation ID and a random resume token, call
   `OpenRealm` and send the `Credentials` to the page. If the reply is lost, the
   same arguments return the same Realm. Keep credentials out of URLs, logs, unit
   configuration and plugin modules.

An application that creates and destroys documents itself uses `OpenDocument`
instead and calls `Document.Destroyed` when a document is gone.

## Prepare and use units

The application or the page can choose what a page uses:

- `ActivateUnit` prepares a unit and returns its execution, which can own Uses.
- `AcquirePlan` acquires a plan of the application. The Runtime in the page issues
  the command for it.
- The page can read the Points in `BridgeConfig.Points`, choose members and
  acquire them. The Host refuses the choice with `ErrStaleBinding` when one of the
  Points that it was made from has changed. Read again and choose again.

In Go an export of a browser unit is an `Object`, the ID of a value that only its
document can use. `Route` lets a native event pass between two members of one Use.

## Exit

Only the document knows when its objects are gone. The Host keeps an execution,
its providers and its releases until the Runtime has stated the exit or the
application has called `Document.Destroyed`. Navigation, a closed connection and a
missing heartbeat prove nothing. `Retained` lists the exits that are still owed
and the releases that they need.

`SealRealm` stops a Realm from starting anything new. A restarted Host seals every
earlier Realm. `ResumeRealm` then gives the page a new credential, with which it
can deliver the exits that it still owes.

## Repeated requests

The Runtime can repeat every control request. A refusal is final. After any other
failure a repeated request takes effect at most once and gets the original answer.

A copy of a request can arrive after what it created is gone. The two requests
that create something, `Publish` and `Acquire`, therefore carry a `CommandID`.
`Withdraw` ends a command, even before it arrives, and removes what it created.
One Runtime must issue all commands of a Realm.
[protocol.go](protocol.go) describes every message.

## Limits

| Limit | Bounds | Default |
| --- | --- | --- |
| `MaxRealms` | Open Realms. A sealed Realm without executions does not count. | 64 |
| `MaxPending` | Executions of all Realms whose exit is owed. | 4096 |
| `MaxMessageBytes` | One control message. A plan or Use is refused when the pending work of its Realm would no longer fit into one. | 4 MiB |

The `MaxRequestBytes` of the SQLite store also limits the approval of each
execution and Use.

## Types for your own API

`WriteTypeScriptTypes` generates TypeScript types and decoders from Go types.
`WriteTypeScriptHTTP` also generates a client for a list of `HTTPOperation`
values, from which the application mounts its handlers. A 64-bit integer becomes
a `JSONNumber`, because a JavaScript number cannot hold every value. A type with
its own JSON methods needs a `JSONSchemaModel`, and a string enum a
`JSONSchemaEnum`.
