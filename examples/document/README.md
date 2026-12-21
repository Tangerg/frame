# Document workbench consumer

The workbench owns document revisions, conversion selection, task states, result
persistence and authentication. Frame owns binding admission, implementation
lifetimes, durable submission evidence, the browser execution boundary and
immutable release content. `Open` returns an `App`; `app.Host()`, `app.Store()`
and `app.Contracts()` expose the components issued for that workbench.

## Tasks

The Markdown converter imports the native file service once. A task captures one
converter and an ordered validator collection in one Snapshot, and `CommitTask`
validates that capture in the SQLite transaction that creates the queued task.
The task row keeps its binding while queued, unsettled or publishing, so
replacement is refused even when nothing is running. Use a fresh database for
this schema. SQLite checks the execution epoch, result and failure against the
task state. A staged publication needs both the intent and the expected receipt.

Rebuild document plugins against version 2 of the file reader, converter,
validator and preview contracts. `AcquireFileReader` binds the source directory to
the file unit's setup. `FileReader.Read` verifies the captured revision and
returns the text. Converters return HTML and a title. Read the source from
`Task.Definition.Source` in Go, `definition.source` in CLI output and `source`
on the HTTP task view. Readiness reports the source captured at update start.

- Queuing the same task ID and path returns the original submission; a different
  path conflicts. A completed task returns its result without converting again;
  a source whose digest changed after queuing is rejected.
- `unsettled` is the business obligation; its run separately reports `active`,
  `settlement_pending` or `outcome_unknown`. A known result survives a failed
  write and a repeated `Run` retries only persistence. `Cancel` keeps a known
  result. A failed execution retains its original error locally and persists
  a bounded UTF-8 diagnostic. An uncertain result is never replayed.
- Shutdown seals admission, cancels and joins runs, then settles their known
  results. A full receipt ledger reclaims settled, unretained evidence.

A neutral ZIP release adds a browser preview Unit and a static-resource theme
Unit. Preview modules are verified against their content digests and receive
native DOM objects in their own Realm; theme reads return immutable bytes.

## Replace the built-in converter

Open **Converter update**, select a revision and choose **Start update**; the
current **Document path** is converted and validated against the replacement.
While an update is applying, draining or checking, new task admission pauses.
If a readiness callback panics or exits, the update reports `failed` and keeps
the installation's commit decision. Start an update with a new ID for the
installed revision to check it again before admitting tasks.

If blocked, the status names the retained tasks, their releases, the business
owner or Use and live instance holds. Settle those tasks, then choose **Continue
original update**; the update ID keeps its captured record and revision. The
status also reports the commit conclusion, affected and retired instances,
pending cleanup, task settlement and durable proofs. The replacement reports
`ready` once old instances retire and the captured document converts through the
new binding. A stale expected record ends the update; start a new one to roll
back or check another document.

API: `POST /api/converter/updates` with `{id, revision, path}`,
`GET /api/converter/updates?id=...` and `POST /api/converter/updates/continue`
with `{id}`.

## Run the CLI

```sh
mkdir -p /tmp/frame-documents
printf '# Hello\nAn original document.\n' > /tmp/frame-documents/hello.md
go run ./examples/cmd/document \
  -documents /tmp/frame-documents -state /tmp/frame-document-state \
  -document hello.md -task original-task -command convert
```

`-command queue` commits a waiting task, `run -task <id>` runs it and `status`
observes it. Only `queue` and `convert` create an ID when `-task` is omitted. A
task left `unsettled` after reconstruction is not replayed; cancel it explicitly.

## Publish a rendered document

`-publications /absolute/path` queues conversions for publication. The task
captures the publisher identity, command ID and binding, and records the expected
digest and size before dispatch. The publisher writes privately and publishes
`<commandId>.html` only after all bytes arrive; its identity lives in
`.frame-publisher`, which moves with the receipts. Downloads (**Download HTML**,
or `result.publication.path` with the bearer token) verify every byte against the
receipt. If a reply is lost, `-command run -task <id>` checks the original
receipt; a missing receipt keeps the task `publishing`.

## Run the Web consumer

```sh
npm ci
npm run build
go run ./examples/cmd/document -command generate -out examples/document/web/src/api.generated.ts
npm run build --workspace @frame/example-document-web
go run ./examples/cmd/document -command serve \
  -documents /tmp/frame-documents -state /tmp/frame-document-state \
  -web examples/document/web/dist
```

On Windows, serve from an NTFS user directory with the same flags.

The Go HTTP operations own methods, paths and DTOs; `DocumentServer.request`
selects a generated operation and validates both sides. Task IDs travel in the
query string (`GET /api/tasks?id=...`). The server listens on `127.0.0.1:8088`
and stores `application-token` privately (mode 0600 on Unix). That token
authorizes business commands and Realm bootstrap; the Realm credential only
authorizes its Frame control session.

Use **Release preview** before replacing the page: it seals the Realm, closes its
JavaScript resources and waits for proof acknowledgement. Disconnects, new
windows and cache deletion are never exit evidence. **Reconnect Host** lets a
surviving page deliver old proofs after reconstruction, limited to cleanup.
After release, **Reload page** becomes available and a fresh approval needs the
token again. `PreviewConnection` owns the idle, opening, opened, resident and
released states; `PreviewSession` owns the acquisition, snapshot and Use.
Changing the task ID clears the previous result and retires its preview Use
through the original session.

The example trusts only the archive built from its embedded assets and accepts no
external packages.

## Verification

```sh
go test -race ./examples/document ./runtime/browser
go build -o /tmp/frame-document ./examples/cmd/document
npm run build --workspace @frame/example-document-web
FRAME_DOCUMENT_BINARY=/tmp/frame-document npm run test:workflow --workspace @frame/example-document-web
FRAME_DOCUMENT_BINARY=/tmp/frame-document \
  FRAME_CHROME_EXECUTABLE=/path/to/chrome npm run test:browser --workspace @frame/example-document-web
```

`test:workflow` drives the real Go process with Happy DOM; `test:browser` uses
Chromium. `FRAME_BROWSER_EVIDENCE=/path/to/evidence.json` records the engine
version and scenario results.
