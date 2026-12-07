# TypeScript document author task

A maintainer-authored public-API exercise: new native JavaScript FileReader,
Converter and Validator Units written with `@frame/sdk`, executed by the Go Host's
approved plans through `@frame/sdk/browser`. Neither package needs React or a
product runtime.

## Units

`src/plugins.ts` holds the author code. The Converter imports FileReader through
its `files` slot; FileReader reads the HTTP source with the admitted call's
AbortSignal and verifies the revision; the Converter escapes the text into HTML;
the Validator contributes title-validation metadata and an implementation, public
only after setup and Host admission. A Point export returns one
`contribution(metadata, value)` under its declared key.

The document consumer owns the contract identities and DTOs in
`examples/document/contracts.go`; `src/contracts.generated.ts` projects them and
`contracts.ts` adds the native function signatures. All functions stay in one JS
Realm.

The `partial` Unit fails setup after reserving a resource and staging a
contribution. Its error contains the Blob URL so the test can verify the original
owner revoked it; the failed Unit never publishes.

## Client

`src/client.ts` is the application's composition layer:

- `const converter = await client.activate("converter")` then
  `client.createConversion(converter, reference)` returns a query task before
  dispatch. The task owns its Snapshot and acquisition identities.
- `task.run()` captures the Converters and Validators Points in one snapshot,
  applies named selection rules and acquires one Use, then returns an
  `Acquired<RenderedDocument>` backed by a Blob URL whose cleanup is reserved
  before creation and owned by that Use. Abandoned selection closes the Snapshot
  and keeps the selection error visible if cleanup also fails.
- After a lost acknowledgement, call `run()` again on the same task: it retries
  the original request and converts once. Never create another task to retry an
  unknown one.
- `task.close()` stops conversion, closes the Snapshot, resolves an uncertain
  acquisition without running the Converter and waits for the Use's close proof;
  a failure stays retryable. The application closes unsettled tasks before
  stopping its control pump.

Application requests live in a Lifetime separate from the cleanup transport.
`client.close()` seals admission, cancels requests, closes tasks, asks the
application endpoint to seal the Host Realm (covering plans the Runtime has not
observed), joins requests and proofs, then closes the transport. Concurrent
closes share one attempt; a failed close keeps admission sealed and the cleanup
channel open for a retry.

The Go application owns endpoint paths, models and success statuses and generates
their TypeScript projection and decoders, which the client passes to
`connectAuthor(bootstrap, protocol, report)`. Reads use
`client.request(protocol.httpRequest("activity", undefined))`. Activation reads
and validates the whole bounded body before creating a plan and returns the
execution's ID and generation; the seal request carries no Realm or credential
and succeeds with an empty 204. Responses share the Host's message budget.
`go generate` formats the projection with the lockfile-pinned Prettier.

`client.failures` holds at most 32 immutable text diagnostics (name and message
capped at 512 UTF-16 code units) and `omittedFailures` counts discarded ones. An
optional observer passed to `connect` sees the original error; its failures are
recorded without stopping recovery and are not awaited at shutdown.

## Build and run

The build projects each Unit into a `manifest.json` with the package name,
version and bundled `plugin.mjs`. `authorhost -state <directory> -package dist`
and `frame package --source dist --out plugin.zip` derive the same release; the
client stays outside it.

```sh
npm ci
npm run build
GOWORK=off go run ./examples/cmd/authorhost \
  -generate examples/authoring/browser/src/contracts.generated.ts
GOWORK=off go build -o /tmp/frame-authorhost ./examples/cmd/authorhost
npm run build --workspace @frame/example-author-browser
FRAME_AUTHOR_HOST_BINARY=/tmp/frame-authorhost npm run test:workflow --workspace @frame/example-author-browser
```

The workflow uses a real Go process, SQLite, loopback HTTP and native JavaScript
in Node, with no mock Host. It covers conversion, a nonempty Validator
diagnostic, multi-Point acquisition, resource access after the callback, Blob
revocation, cancellation of a pending body, lost Snapshot and acquisition
acknowledgements, closing an uncertain acquisition and failed setup. Chrome DOM
execution is covered separately by the document workbench browser workflow.

For an independent exercise, copy this directory into a new npm project, install
the `@frame/sdk` tarball with its own lock and install the fixture with
`GOWORK=off go install github.com/Tangerg/frame/examples/cmd/authorhost@<release>`.
The committed projection needs no Go compiler; regenerate it only with the same
release.
