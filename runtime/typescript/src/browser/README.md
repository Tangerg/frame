# Browser runtime

`@frame/runtime/browser` runs units in one page, which Frame calls a Realm. The
[Go bridge](../../../browser/README.md) decides what the page may run. This
package loads and runs it, and tells the Host when it has ended.

Units in a page are trusted code. Nothing isolates them from each other or from
the application.

## Connect a page

Open one session for each page:

```ts
import { connectRealm } from "@frame/runtime/browser";

const session = connectRealm({
  transport: { endpoint, credential, maximumMessageBytes },
  modules: { maximumBytes: 16 * 1024 * 1024 },
  preparationCapacity: 4,
  remote: (binding, lifetime) => connectProvider(binding, lifetime),
  onError: (error) => console.error(error),
  seal: () => application.sealRealm(),
  resume: () => application.resumeRealm(),
});
```

| Option | Purpose |
| --- | --- |
| `transport` | The control endpoint and the credential of the page. The endpoint needs HTTPS or a loopback address. Keep the credential away from units. |
| `modules` | The size limit for modules from the origin of the endpoint, or a function that returns the bytes of a module. |
| `preparationCapacity` | How many units prepare at the same time. |
| `remote` | Returns the implementation of an import whose provider is outside the page. |
| `onError` | Receives failures that no call returns, such as a lost connection or a unit that cannot prepare. |
| `seal` | Asks the application to seal the Realm. `close` calls it. |
| `resume` | Returns a new credential for the same Realm. A repeated `close` calls it. |
| `load` | Returns the unit of a module that has no unit as its default export. |

After a lost connection the session tries again by itself. New work fails until it
succeeds. To change the endpoint or the credential, call `reconnect`; if that
fails, the session keeps the current ones.

## Use what units provide

Read the points, choose members and acquire them together:

```ts
const snapshot = await session.snapshot([previews.ref]);
const use = await session.acquire({
  owner,
  reads: snapshot.reads,
  selections: [select(snapshot, previews, "highest-priority", choose, decodeMetadata)],
});
try {
  await use.with(use.objects[0], previews, (preview, signal) => preview.show(document, signal));
} finally {
  await use.close();
}
```

- `choose` receives the members with their metadata and returns the ones to use, in
  order. The name before it identifies your rule.
- `owner` is the execution or the Use that needs the result. An execution is named
  by the application that activated it, a Use by its `scope`. A Use ends with its
  owner.
- If one of the points has changed, `acquire` fails with `stale_binding`. Read again
  and choose again.

When the application chooses on its server, call `session.acquireFrom`. It gives
your request the command to pass to `Bridge.AcquirePlan`.

After a failed acquisition you have nothing to release and nothing to repeat. The
Host may have opened the Use although its answer was lost, so the session withdraws
the request. Until the Host has recorded the withdrawal, it can still hold the Use.
`session.flush()` waits for that.

`session.route` delivers a native event from one member of a Use to another. It
needs the grant that `Bridge.Route` returns.

`session.publication` creates a member for a point after its unit has started, and
its `publish()` adds the member. The unit must declare the point, and the name must
be new in this execution.

## Modules

Build each module as one file, because a relative import does not work in it. The
runtime compares the bytes with the approved digest and imports them through a
Blob URL, so the content security policy of the page must allow `blob:` scripts.
Node cannot import a Blob URL and gets a data URL.

JavaScript cannot unload a module. The runtime therefore fails with
`reload_required`, until the page is loaded again, for:

- another release of an installation that the page has already run;
- a module that nothing in the page uses any more;
- a module that failed during its evaluation.

## Close

`session.close()` seals the Realm, ends all executions and Uses, and waits until
the Host has recorded every exit. If something has not ended, it fails and can be
called again. Load the page again afterwards.

An execution or Use counts as ended only after its last cleanup. The session then
tells the Host, and tries again after a lost connection. `session.flush()` waits until
the Host has recorded everything that has ended so far. It fails while the Host cannot
be reached and can be called again.

A page can disappear without `close`. The application then has to
[tell the Bridge](../../../browser/README.md#exit).

## Errors

The Host and the runtime report a failure as a `RealmError`. Four of its codes call
for an action:

| Code | Meaning |
| --- | --- |
| `unavailable` | The Host cannot answer now. Try again later. |
| `outcome_unknown` | The answer was lost. The Host may have done it. |
| `close_unconfirmed` | Something has not ended. Close again. |
| `reload_required` | The page must be loaded again. |

Every other code is a refusal: what you asked for has not happened.

## Author projects

`connectAuthor` from `@frame/runtime/browser/author` connects the page of an
[author project](../../../../examples/authoring/README.md) with the bootstrap and
the generated API of its Host:

- `client.activate(unit)` prepares a unit and returns its execution.
- `client.query(owner, query)` returns a task. `run` acquires what the query
  selects and calls it, and `close` releases it.
- `client.request(protocol.httpRequest(name, input))` calls the application.
- `client.close()` ends all of this.
