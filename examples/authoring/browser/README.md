# TypeScript document author task

This is a maintainer-authored public-API exercise. It is not an external-user
study. The author implements new native JavaScript FileReader, Converter and
Validator Units using `@frame/sdk`, while the application uses `@frame/sdk/browser`
to execute the original Go Host's approved plans. Neither package requires
React or a product-specific runtime.

`src/plugins.ts` contains the author code. The Converter imports FileReader
through its declared `files` slot at setup. The FileReader reads the original
HTTP source using the admitted call's AbortSignal, then verifies the document
revision. The Converter escapes source text and emits HTML. The Validator
contributes document-title validation metadata and a callable implementation.
Its contribution becomes public only after successful setup and Host admission.

The document consumer owns the contract identities and value DTOs in
`examples/document/contracts.go`. The generated projection in
`src/contracts.generated.ts` comes from those exact declarations. `contracts.ts`
supplies the native JavaScript function signatures. All functions remain in the
same JS Realm; this is not a claim that Go and JavaScript native function values
are interchangeable across a protocol.

`src/client.ts` is the example application's composition layer.
After `const converter = await client.activate("converter")`,
`client.createConversion(converter, reference)` returns a query task before any
dispatch. The task owns its original Snapshot and acquisition identities.
`task.run()` captures the Converters and Validators Points in one snapshot,
applies named selection rules, and acquires one original Use. It converts and validates through that Use, then
returns a resource-valued `Acquired<RenderedDocument>` backed by an actual Blob
URL. The SDK reserves the resource cleanup before creation. The convenience
handle's `close` and `wait` target the original approved Use, which also owns the
result resource. It does not mirror the resource lifecycle in application state.
Abandoned selection closes its original Snapshot through the authenticated
control port, including missing Converter or Validator candidates. The original
selection error remains visible if cleanup also fails.
If a Snapshot or acquisition acknowledgement is lost, call `run()` again on that
same task. It retries the original request, shares an in-flight admission, and
starts conversion only once. `task.close()` stops further conversion, closes its
Snapshot, resolves any uncertain acquisition, and waits for the Host to
acknowledge the original Use's close proof.
A failed close remains retryable on that task. Closing an uncertain admission
does not run the Converter. Do not create another task to retry an unknown one.
The application retains unsettled tasks and closes them before stopping its
control pump, so dropping a UI handle cannot discard an uncertain request.
Closing removes the Blob URL, invalidates subsequent access, cancels active work
and joins it before the Use's proof can release protection.

Application requests, including their response bodies, belong to a separate
Lifetime from the cleanup transport. `client.close()` seals local admission,
cancels those requests and closes the original query tasks. It then asks
the authenticated application endpoint to seal the original Host Realm before
stopping the pump, joins requests and Runtime proofs, and closes the transport
last. Cancelling an activation's HTTP wait cannot prove the Host did not admit
it; Realm sealing also covers a pending plan the Runtime has not observed.
Concurrent closes share one attempt. A failed close keeps application admission
sealed and the cleanup channel available for a retry on the same client.
The Go application owns endpoint paths, input/output models and successful
acknowledgement statuses, and generates their TypeScript projection and runtime
decoders together. The client passes that projection to
`connectAuthor(bootstrap, protocol, report)` from `@frame/sdk/browser/author`.
Application reads use `client.request(protocol.httpRequest("activity", undefined))`.
HTTP activation reads and validates the entire bounded body
before it can create a plan; a second JSON value, trailing data or an oversized
body cannot start work. The seal request has no user-selected Realm or credential
field. Successful activation returns the prepared browser execution's ID and
generation. Sealing confirms shutdown admission with an empty HTTP 204 reply.
Application responses share the Host's advertised message budget with control
responses. `go generate` formats the projection with the locally installed,
lockfile-pinned Prettier before the workspace format check.

The `partial` Unit demonstrates failed setup after a resource has been reserved
and a contribution staged. It intentionally throws an error containing its Blob
URL so the exercise can verify that the original owner actually revoked it. The
failed Unit never contributes a public Validator. No special framework failure
switch or replacement cleanup owner is used.

## Build and run

The trusted Go fixture reads the already-built module bytes, registers the
original document descriptors, installs the authored Units and exposes the real
authenticated `browser.Bridge`. The build script projects Units from their
actual `defineUnit` declarations; it does not ask an author to repeat contract
hashes, slots, export tables, LocalPlans or exit proofs. The fixture chooses the
`browser-js` execution profile and the Host's unique-provider policy. Author
imports are plain `ImportDeclaration` values: a declaration names no provider.

From the repository root, build the SDK and application fixture, then regenerate public types:

```sh
npm ci
npm run build
GOWORK=off go run ./examples/authoring/browser/cmd/authorhost \
  -generate examples/authoring/browser/src/contracts.generated.ts
GOWORK=off go build -o /tmp/frame-authorhost ./examples/authoring/browser/cmd/authorhost
```

From the same repository root:

```sh
npm run build --workspace @frame/example-author-browser
FRAME_AUTHOR_HOST_BINARY=/tmp/frame-authorhost npm run test:workflow --workspace @frame/example-author-browser
```

The workflow is a mandatory real Go-process, SQLite, loopback HTTP and native
JavaScript test. It has no mock Host or LocalPlan. It verifies successful
conversion, a Validator's nonempty diagnostic, one multi-Point acquisition,
resource access after the initial callback, actual Blob revocation, cancellation
of a pending HTTP body, lost Snapshot and acquisition acknowledgements, closure
of an uncertain acquisition, and failed setup without publication. Native JavaScript
executes in Node in this exercise. Actual Chrome/DOM execution is tested by the
separate document workbench browser workflow; the two environments must not be
reported as equivalent.

For an independent author exercise, copy this directory into a new npm project,
install the `@frame/sdk` tarball, create an independent lock and build the fixture with `go install
github.com/Tangerg/frame/examples/authoring/browser/cmd/authorhost@<release>`. Use
`GOWORK=off` and the public module artifact. The committed generated contract
projection is sufficient; this npm author project does not need a Go compiler.
When regenerating that projection, invoke the fixture from the exact same
release. No workspace links, checkout imports, React or product SDK
dependencies are part of that independent project.

## Author observations

The client exposes `failures` as immutable, bounded text diagnostics and
`omittedFailures` as the number discarded during a longer outage. It retains at
most 32 records, with each name and message limited to 512 UTF-16 code units;
it never keeps the original exception or its cause graph. An optional second
argument to `connect` can observe the original error synchronously for an
application-owned sink. An observer's synchronous throw or rejected returned
Promise or thenable is recorded in the same bounded diagnostics without stopping
connection recovery. The client does not wait for observers during shutdown.

The maintainer consulted Frame's README, the SDK and Browser README files, the
public `defineUnit`, `Setup`, `Lifetime`, `acquire`, `select`, `Runtime`,
`RealmModules`, `ControlPump` and Bridge APIs, and the document contract source.
Prior experience implementing these packages is part of this exercise.

The value returned from setup uses the declared export key. A Point returns a
single `contribution(metadata, value)`; Runtime freezes its metadata and stages
the object exactly once before publishing the whole batch.

The first integration attempt reported `required import files`: the fixture had
incorrectly projected an unresolved slot as an exact empty provider list. The
fix was to remove provider selection from the author DTO and leave it with the
Host's application policy. The subsequent full workflow passed. Command times
and final release hashes belong in the external acceptance record. The complete
learning and implementation interval was not measured, and no independent
third-party author completion time is claimed.
