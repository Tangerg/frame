# Document workbench consumer

The workbench owns document revisions, conversion
selection, task states, result persistence and authentication. Frame owns exact
binding admission, implementation lifetimes, durable submission evidence, the
browser execution boundary and immutable release content.

`Open` returns an `App` value. Its HTTP handlers, task runs and shutdown
retain the original workbench. Use `app.Host()`, `app.Store()` and
`app.Contracts()` to access the components issued for that workbench.

The native file service is imported once into the Markdown converter's setup.
The consumer captures one converter and an ordered validator collection in one
Snapshot. `CommitTask` validates that capture under the same Admission and SQLite
transaction that creates the original queued task. The business table retains
its complete binding while queued or unsettled, so replacement is refused even
when no callback is executing. SQLite indexes the ID in the admitted task
definition and returns that same ID as the submission evidence. Starting and
finishing update the row identified by the original submission sequence.
When the receipt budget fills, the owner can reclaim synchronized, unretained
evidence while reserving the next submission. The task remains readable by ID.
Use a fresh workbench database with this schema.

Completion removes the business reference while
preserving the original task and its submission conclusion. Each original run
belongs to the application Lifetime through result persistence and Use release,
so shutdown cannot close SQLite after the final callback but before settlement.
`unsettled` describes the business obligation, not a live callback. The original
run separately reports `active`, `settlement_pending` or `outcome_unknown`.
An interrupted callback retains its original run until explicit cancellation;
panic continues to propagate. A known result survives a failed write in that
run and a repeated `Run` retries only its persistence. `Cancel` also preserves
a known result instead of replacing it with a cancellation. An uncertain result
is never replayed. Shutdown seals admission and requests cancellation before it
joins the original runs. It settles known results from those runs after they exit
and reports any write failure. The runs retain the Store until `Run`, `Cancel`,
or `Close` confirms settlement.

The same application installs a neutral ZIP release containing a browser preview
Unit and a static-resource theme Unit. Browser modules are verified against their
approved content digests before evaluation. The preview receives native DOM
objects within its own JavaScript Realm; its actual iframe belongs to the
accepted Use. Theme reads return detached immutable bytes through the Go static
resource driver. No universal JSON invocation emulates a native DOM contract.

## Replace the built-in converter

Open **Converter update** in the workbench, select a revision and choose
**Start update**. The workbench uses the current **Document path** to capture
the source revision for a real conversion and validation against the replacement.

If the update is blocked, the status names the retained tasks and their exact
releases, the original business owner or Use and the live instance holds.
Run or cancel the blocking tasks through their original operations, then choose
**Continue original update**. The same update ID keeps the installation record
and source revision captured when the operation began. Use **Refresh update
status** at any stage. The operation can be observed by ID after a lost HTTP
reply while the workbench is running.

The status reports the Host commit conclusion, the original affected and
retired instance IDs, pending cleanup, original task settlement and any durable
Use or execution proofs. An unsettled task also shows whether its original run
is active, waiting for settlement or has an unknown outcome. A native instance's
retirement comes from joining the Host's original retirement. Durable rows
appear for executions that required durable protection. If Use resources have
released but SQLite settlement failed, the status shows the original Host close
ID and settlement error beside the pending durable approval. The replacement
reports `ready` after the original instances retire and the captured document converts
through the admitted new binding. The workbench pauses new task admission while
applying, draining or checking a replacement, including while it is blocked.
Admission stays paused after a committed update fails its readiness check.

While blocked before commit, the old revision remains callable. A stale
expected record ends that update. A recovery barrier requires reconciling the
original authority before a new decision. To roll back or check a different
document after a failed probe, start a new update. Completed tasks keep their
original results.

API callers can submit `{id, revision, path}` with `POST /api/converter/updates`,
read the operation with `GET /api/converter/updates?id=...` and continue a
blocked operation with `POST /api/converter/updates/continue` and `{id}`. The
running workbench retains its latest update. The installed release, task
receipts and execution protection have their own durable recovery paths.

## Run the CLI

From the Frame module:

```sh
mkdir -p /tmp/frame-documents
printf '# Hello\nAn original document.\n' > /tmp/frame-documents/hello.md
go run ./examples/cmd/document \
  -documents /tmp/frame-documents -state /tmp/frame-document-state \
  -document hello.md -task original-task -command convert
```

`-command queue` commits a waiting task. `-command run -task original-task` runs
that original task, and `-command status` observes it. Queuing the same task ID
and source path returns the original submission, including for concurrent
requests. A different path for an existing task ID is a conflict.
Repeating a completed task
returns its original result without invoking the converter again. A source file
whose digest changed after queuing is rejected. A task found in `unsettled` after
Host reconstruction is not silently replayed; explicit cancellation can release
that old application's business reference.

`run` and `status` require `-task`; only `queue` and `convert` create an
identity when it is omitted. Invalid arguments are rejected before the workbench
opens application state. Each invocation owns its flags and cancellation context.

## Publish a rendered document

Pass `-publications /absolute/path` to queue conversions for publication to a
separate artifact directory. Use a document that passes the configured
validators. The original task captures the publisher identity, command ID and
exact plugin binding. The task keeps those releases while publication is pending.

The application records the expected digest and byte count before dispatch.
The publisher writes the rendering in a private file and publishes it under
the command ID only after all bytes arrive. The task result carries the
publisher's receipt and an authenticated download path for a completed task.
In the workbench, select **Download HTML** in the original result. HTTP
clients send the application bearer token to that task's `result.publication.path`.
The application opens the original publisher's file and verifies all bytes
against the recorded receipt before returning the attachment. The publisher
retains the rendering at `<commandId>.html` in its private directory.
Its durable identity lives in the private `.frame-publisher` file. Move or
restore this file with the receipts. A fresh directory opened at the same path
gets its own identity and cannot take over an earlier task.

If the write's reply is lost, call `-command run -task <original-id>` with the
same publication directory to check the original receipt. The task completes
only if that receipt matches its recorded expectation in the original task
transaction. Once observed, the receipt can settle even if the caller disconnects.
A missing receipt keeps the task in `publishing`. Conversion and publication
remain a single original business operation across Host reopen.

## Run the Web consumer

Generate its operation and DTO projection from the Go application, then build the Web
entry from the repository root:

```sh
npm ci
npm run build
go run ./examples/cmd/document -command generate -out examples/document/web/src/api.generated.ts
npm run build --workspace @frame/example-document-web
go run ./examples/cmd/document -command serve \
  -documents /tmp/frame-documents -state /tmp/frame-document-state \
  -web examples/document/web/dist
```

On Windows, run the same build commands from PowerShell and serve from a user
directory on NTFS:

```powershell
go run ./examples/cmd/document -command serve -documents ./documents -state ./.frame-document -web examples/document/web/dist
```

The Go HTTP operations own methods, paths, request types and response types.
`DocumentServer.request` selects one generated operation; it validates inputs
before dispatch and admits the complete response at the HTTP boundary. Missing
or malformed command replies retain an unknown outcome. A caller can observe
the original task with `GET /api/tasks?id=...`; IDs travel in the query so dot
segments, slashes and URL punctuation cannot select another route. Duplicate,
unknown and missing query members are rejected before lookup. Generation first
validates the complete projection, then atomically replaces the previous file.

The default listener is `127.0.0.1:8088`. The server stores `application-token`
in its private state directory and never logs its contents. Unix sets mode
0600; Windows uses the user directory's access control list.
Enter that token in the workbench, connect the preview, and convert a document.
The application token authorizes business commands and Realm bootstrap; the
separate Realm credential authorizes only its original Frame control session.

Use **Release preview** before replacing the page. This seals that Realm in the
Go Host, closes its original JavaScript resources, and waits for durable proof
acknowledgement. Disconnects, a new window and module cache deletion are never
treated as evidence that an old execution stopped. A surviving page can use
**Reconnect Host** to submit old proofs after Host reconstruction; that old
Realm is limited to cleanup.

Once release is acknowledged, **Connect preview** is disabled and **Reload page**
becomes available. The connection owner permits reload only after the original
pump has joined Runtime release and proof acknowledgement. A closed page cannot manufacture another
Realm or module cache in the same JavaScript environment. Enter the application
token again after reloading to obtain a fresh approval.

`PreviewConnection` owns the mutually exclusive idle, opening, opened, resident
and released states. An initial credential refusal leaves the connection idle.
An uncertain opening retains its original operation. An acknowledged opening
survives contract discovery failure. `PreviewSession` owns
the original preview acquisition, snapshot and native Use. Connection recovery
and preview mounting compose `SerialActions` with the same action Lifetime, so
release seals both queues before waiting for their actual work. The workbench
renders these owners without keeping a second set of session flags. The browser SDK owns the authenticated control channel, joins retired
requests and releases each credential when its transport closes. The preview
supplies the application-specific Realm seal and selection policy.
A failed release retains that original session. Retrying **Release preview**
resumes its cleanup channel even after Host credentials rotate; action admission
stays closed, and recovery never opens another Realm or reactivates the preview.

The example trusts only the exact archive assembled from assets embedded in its
executable. Its HTTP API does not accept arbitrary package installations. An
application that accepts external packages must supply its own trust policy.

## Verification

```sh
go test -race ./examples/document ./sdk/go/browser
go build -o /tmp/frame-document ./examples/cmd/document
npm run build --workspace @frame/example-document-web
FRAME_DOCUMENT_BINARY=/tmp/frame-document npm run test:workflow --workspace @frame/example-document-web
FRAME_DOCUMENT_BINARY=/tmp/frame-document \
  FRAME_CHROME_EXECUTABLE=/path/to/chrome npm run test:browser --workspace @frame/example-document-web
```

The workflow tests start the real Go HTTP process and exercise the actual
JavaScript Runtime, module evaluation, DOM resource, SQLite task and release
proofs. The DOM workflow uses Happy DOM, so it is not browser-engine or
browser-unload coverage. The second workflow publishes a dynamic native object,
selects it through the real Host, verifies original object identity within its
Use, and closes its execution without a separate withdrawal. It loses the Host's
committed proof acknowledgement and verifies that retry sends the same proof
without repeating cleanup.

`test:browser` uses Playwright with an actual Chromium engine. Set
`FRAME_CHROME_EXECUTABLE` to an existing executable, or omit it to use a browser
installed for Playwright. The test verifies a real iframe and stable original
result, activation retry after an interrupted module download, committed-proof
acknowledgement loss, a killed and reconstructed Go Host with cleanup-only
reconnection, and an actual page reload before a new Realm is approved.
Optional `FRAME_BROWSER_EVIDENCE=/path/to/evidence.json` writes the
observed engine version and scenario results. Neither suite treats a closed page
or a disconnected transport as exit evidence.

The Go tests separately verify retained bindings across Host reconstruction,
source revision rejection, preparation/disable races, stable original results
and the static-resource driver.
