# Controlled author development

`framedev` runs the same controlled development loop for the [document
author](../browser/README.md) and the [image author](../image/README.md). It
watches the project, runs its build, captures an immutable candidate, updates the
original Host installation and replaces the Realm. The author client decides
which Units to activate and runs the read-only query that demonstrates readiness.

This example uses the real Go Host, SQLite, Browser Bridge, public SDK Runtime and
author client. Node coordinates the author Realm over loopback HTTP. By
default it runs the Runtime in Node. Set `FRAME_CHROME_EXECUTABLE` to a Chromium
binary to run the same Runtime and client in a real browser page through
Playwright. Plugin and npm build code run with the local developer's OS privileges.

## Run a browser author project

From the repository root, with the Go version declared in `go.mod` and the Node version declared by
[the SDK manifest](../../../sdk/typescript/package.json):

```sh
npm ci
npm run build
GOWORK=off go run ./cmd/framedev -author examples/authoring/browser -lockfile package-lock.json -realm examples/authoring/development/realm.mjs
```

For the Chromium loop, set the executable before running the same command:

```sh
FRAME_CHROME_EXECUTABLE=/path/to/chromium GOWORK=off go run ./cmd/framedev -author examples/authoring/browser -lockfile package-lock.json -realm examples/authoring/development/realm.mjs
```

Edit `examples/authoring/browser/src/plugins.ts`, for example changing the
converter's returned `title` to `"Preview: " + title`, and save. JSON events on
stdout identify the original development operation, its observed commit
conclusion and the author client's `result` on success. Build and plugin
diagnostics use stderr. Bearer credentials travel only over the private child
bootstrap pipe, not those events or artifact URLs.

The command accepts these optional flags:

| Flag                  | Meaning                                                                                                                                                                  |
| --------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `-author <directory>` | A browser author project. Defaults to the working directory.                                                                                                             |
| `-lockfile <path>`    | The npm lockfile used to install the build dependencies. Defaults to `package-lock.json` in the author project. An explicit path is resolved from the working directory. |
| `-realm <path>`       | The trusted application Realm program; defaults to `realm.mjs` in the author project, which a standalone project receives from `project.mjs`. Keep its generated contract projection beside it. |
| `-state <directory>`  | A new private directory under an existing parent for this session's SQLite authority.                                                                                    |
| `-once`               | Build, prepare, run the readiness query, release the original Realm and Host, then exit.                                                                                 |
| `-generate <path>`    | Generate the application's TypeScript pipe DTOs and method/limit values without opening state.                                                                           |

The default state directory is temporary and is removed only after confirmed
shutdown. An explicit state directory remains available for inspection.

While watching, type a command followed by Enter:

| Command  | Result                                                                                                                                          |
| -------- | ----------------------------------------------------------------------------------------------------------------------------------------------- |
| `status` | Observe the current or most recent original operation. `callable` records a successful readiness query for that operation.                      |
| `reload` | Build immediately. While an operation is pending this joins that same operation, without starting another build or update.                      |
| `query`  | Run one fresh read-only query on the current client. A pending query or update refuses another query.                                           |
| `quit`   | Join the current operation, original client cleanup, original child process, Host, HTTP server and Store. Ctrl-C and SIGTERM use the same path. |

The `status` command returns a `status` event with the original operation ID
and the UTC `observedAt` time when the read began. Its `diagnostics` collects
observations from their original owners.

| Field                                                                 | Evidence                                                                                                                                                                                                                                                                                                    |
| --------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `expectedRelease`, `useConflict`, `retainedConflict`, `importFailure` | The release the operation expected and any structured details captured in its original refusal. The Use refusal includes the original admitted binding.                                                                                                                                                     |
| `instances`                                                           | Live Host instances, direct consumer instance IDs, Use IDs and the original Lifetime close outcome. `close.activeWork` counts outstanding Work and `close.pending` names resources awaiting confirmation.                                                                                                   |
| `retained`                                                            | Original business owner IDs and exact releases read from the owners registered with Admission.                                                                                                                                                                                                              |
| `realms`                                                              | Current and original Realm identities, the coordinator child PID, pending requests and its actual `wait` result when observed.                                                                                                                                                                              |
| `executions`                                                          | Durable attempt state, recorded Runtime proof identities and the final exit ID and kind when accepted. `approved` with an execution proof recorded can still be waiting for settlement. `handoff` means exit is proven and the runner acknowledgement is pending. `released` means the attempt has settled. |
| `uses`                                                                | The original Use's `host.close` shows physical release and `host.settlementError` shows an outstanding write failure. `protection.hostRelease` or `protection.realmExit` identifies the proof recorded in SQLite.                                                                                         |
| `errors`                                                              | Sources whose current records could not be fully read. The result of the original update stays in `operation`.                                                                                                                                                                                              |

A terminal operation event admits the next command immediately. Consecutive
reloads emit their progress in order, and shutdown joins the last report.

The Host, Realm and Store are read at their own observation points. SQLite
reads attempt state, Use settlement and recorded proofs together. A coordinator
child's exit and Runtime proof are separate facts. After an instance leaves the
Host's live observations, its durable records still appear for the original
operation. Status has no update or release authority.

The watcher hashes `src`, `build.mjs`, `package.json`, `tsconfig.json` and the
selected npm lockfile. List any additional sources consumed by your build in
the project's `package.json`.

```json
{
  "framedev": {
    "buildInputs": ["../shared/src", "config/render.json"]
  }
}
```

Use paths relative to the author project. Directories and linked workspace
directories are read recursively, with each resolved input read once.
Edits to the list and additions, removals, and edits of the declared inputs
trigger builds. The development state directory is excluded. Declare source
inputs so the build's own outputs cannot schedule another build.

The watcher polls every 300 ms and observes edits during a build
again after that operation ends. The operation's `observedInputs` digest names
what it read before dispatch. `toolchain` records the Node and npm versions
observed at session startup and the development Host's platform. `release`
names the captured plugin declaration and module, and `clientDigest` names the
captured client bytes served to the Realm. The build reads live
source and installed npm dependencies. A client-only edit restarts
the Realm with the existing installation release. The optional `src/assets`
directory serves live local query inputs. Restart the development Host to change
the trusted Realm program or its approved contract registrations.

## Author projects

Projects provide `src/development-contracts.json` to register the exact
Host-approved descriptors. Generate it from the domain declarations alongside
the TypeScript projection. The Host verifies each descriptor and admits the
built candidate against these contracts. The candidate declares its own Units
and does not register new contracts.

The project's npm build accepts one output directory and writes `manifest.json`,
`plugin.mjs` and `client.mjs` there. The manifest lists the bundled module as its only artifact
and every Unit names that entry. `frame package --source <output> --out plugin.zip`
produces the release reported by the development Host. The bundled client exports
`openDevelopment(bootstrap, report)` and supplies `prepare`, `query` and
`close`. `prepare` activates the domain Units and returns the result of the
first real read. Both read methods return a JSON value in the `result` field.
`close` joins the resources that client acquired. The project bootstrap provides
the authenticated Realm, origin and development asset base.

`node examples/authoring/development/project.mjs <author-project> <new-directory>`
copies the project's package name, version and sources alongside the build and Realm tools. Both
author projects import their connection and query lifecycle from the installed
`@frame/sdk/browser/author` package.
See the [independent image project](../image/README.md) for the install and run
commands. The same command can stage the document sources.

## Run a standalone process author project

Copy [the greeting project](process/) to an author directory with its SDK
installed. For Node, install the SDK npm archive in that directory. For Python,
install the wheel into a virtual environment and pass that environment's
interpreter. Run either command from the author directory on POSIX.

```sh
framedev process -runtime node -entry worker.mjs -contract service.json -query greet -input '"Frame"'
framedev process -runtime python -interpreter .venv/bin/python -entry worker.py -contract service.json -query greet -input '"Frame"'
```

The project supplies one `worker` unit without imports and one portable
service export. `-export` selects the exact export name and `-contract-version`
selects its version. The query must be unary. Saving the entry script checks
its syntax and stages those exact bytes. Use a single local entry with installed
SDK dependencies. Bundle local Node modules into the entry before saving it.
Restart the session to change the approved descriptor or interpreter.

The managed Runner starts the original child and owns exit evidence. A syntax
failure leaves the installed worker callable. A successful update joins the
original instance and its durable exit handoff before preparing the successor.
The readiness query runs through the Host's approved Use. `status` reports the
original attempt and settlement, `query` performs a fresh read, and `quit`
joins the current worker, Runner and Host. `-once` runs the same path through
shutdown. Process state defaults to a private directory under the author
project. An explicit `-state` names a new directory under an existing parent
in that project so the staged Node entry can resolve its installed dependencies.

## Browser ownership and update sequence

1. The application captures `Host.Installation("author")` before the build. The
   original record remains the expected value for `Host.Update`; a later read
   cannot silently replace it after another owner changes the installation.
2. The build captures the plugin declaration, module and bundled client from its
   private output, then removes the temporary directory. The development Host
   serves the exact captured client at its digest URL to Node and Chromium.
3. `Host.Update` checks and commits against the original record, retaining its
   configuration. It returns the original instance IDs affected by the change,
   including consumers on other installations. An exact no-op returns no IDs.
   If the release and client bytes match a successfully prepared Realm, the
   application reports `unchanged`. A failed preparation can be retried in a
   fresh Realm using the same installed release.
4. The original client closes its query tasks, seals its Realm, joins
   Runtime cleanup and delivers its release proofs. The application records that
   acknowledgement, joins the original Node child's `Cmd.Wait` and stops serving
   the retired Realm's artifact. A diagnostic from that wait stays attached to
   the completed retirement.
   Before executing author code, the trusted Realm program reports whether the
   document runs in its own process. For an in-process document, an observed
   process exit also proves destruction after an abrupt stop.
   In Chromium mode, the coordinator closes the browser only after the original
   Runtime proofs have settled. A failed proof keeps the same page available to
   retry release.
5. The application joins each instance named by the Host update through
   `WaitInstanceRetired`, and any remaining instances in the sealed original
   Realm. A client-only replacement joins the original Realm without retiring
   installations. `status` can trace the affected consumers and Uses while
   the original owners finish their close and durable settlement.
6. After the old identities retire, a fresh authenticated Realm prepares the
   author's Units through the existing activation API. The module
   source serves the captured bytes at a release-addressed URL, and the Runtime
   checks their content digest. The client acquires, calls and releases the
   capabilities through the original Use. A successful result produces `callable`.

The application operation owns the build/update continuation. Its completion
channel is an observation handle: cancelling one wait leaves the same operation
running and observable. Closing the whole application requests cancellation of
its owned work, while still joining original owners. npm owns its compiler child
processes; shutdown waits for the original build to finish rather than killing
only npm and abandoning its writers. The original reply owns the query slot
through completion, including after a waiter is cancelled. Close has a separate
request and can join the client during either preparation or a query.

There is one active development operation and one application Realm. Phase
events describe that use case's observations; they are not another installation
registry, execution state machine, deployment database or provider selector.

## Failure results

| Final phase                    | Meaning and next step                                                                                                                                   |
| ------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `unchanged`                    | The original expected update was an exact no-op and the existing Realm retains its successful preparation receipt. It makes no new readiness claim.     |
| `build_failed`                 | No update or old-client close was dispatched. The previous implementation remains callable. Fix the source and save.                                    |
| `commit_failed`                | The Host refused this update before commit. A stale expected record may mean an independent update has already withdrawn the previous implementation.   |
| `commit_unknown`               | The original authority has no definite commit conclusion. Automatic new updates are blocked; observe this operation and recover the original authority. |
| `commit_reconciliation_failed` | The Host reports a committed change whose remaining work failed. It is not reported as a refusal or a ready candidate; authority recovery is required.  |
| `retirement_unconfirmed`       | Original client cleanup, original process exit or exact instance retirement has not been confirmed. No successor is declared ready.                     |
| `preparation_failed`           | The candidate may be committed but activation or its first query failed. A corrected candidate first closes the failed Realm.                           |
| `callable`                     | The new candidate prepared and its query result was observed for that operation.                                                                        |

An unconfirmed shutdown emits `shutdown_unconfirmed`, retains state and keeps the
same application owners alive. Fix a recoverable cleanup problem and interrupt
again to join them. Killing the Chromium coordinator leaves its external
document's release unconfirmed. This example deliberately does not claim crash recovery,
zero downtime, overlapping native instances or process-tree containment. Native
Go plugin development still uses rebuilding and restarting its application.

## Automated validation

After installing dependencies and building the SDK:

```sh
GOWORK=off go test -race ./cmd/framedev
GOWORK=off node --test examples/authoring/development/workflow.test.mjs
```

The workflow stages each author in its own directory outside the checkout. It
installs a real SDK tarball and the build tools there, then verifies each lockfile
pins those SDK bytes. The document project exercises lockfile and client-only changes,
build failure preserving old output, a second save while a build is running,
failed preparation, repair and confirmed shutdown during a blocked conversion.
The image project inspects a PNG, replaces the original inspector and reports an
invalid image through its normal query path.
The document project also observes a refused update during an open Use and
follows original child exit and SQLite settlement after a successful update.
The Go tests also cover an independent update during build, immutable module and client
delivery and a real child acknowledging cleanup before a diagnostic exit.

`make test-dev` qualifies the working tree. Use
`python3 scripts/go-consumer.py --development` to install the command and build
and exercise the SDK from one committed source archive. For a published release the
artifact check supplies the checksum-verified SDK tarball to that same workflow.
Set `FRAME_CHROME_EXECUTABLE` to exercise the complete development loop in
Chromium, including revision changes and shutdown during a blocked conversion.

Regenerate the application wire projection after changing its Go DTOs:

```sh
GOWORK=off go generate ./cmd/framedev
```

`realm.mjs` imports the generated method vocabulary and byte limits. The original
author client continues to consume its existing Go-generated HTTP projection;
this development loop does not fork the Frame control protocol or contract IDs.
