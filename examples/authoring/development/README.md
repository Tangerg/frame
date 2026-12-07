# Controlled author development

`framedev` runs one development loop for the [document author](../browser/README.md)
and the [image author](../image/README.md): it watches the project, builds it,
captures an immutable candidate, updates the Host installation and replaces the
Realm. The author client chooses which Units to activate and runs a read-only
readiness query.

It uses the real Go Host, SQLite, Browser Bridge, SDK Runtime and author client.
Node coordinates the Realm over loopback HTTP; set `FRAME_CHROME_EXECUTABLE` to
run the Runtime and client in Chromium through Playwright instead. Plugin and npm
build code run with the developer's OS privileges.

## Run a browser author project

From the repository root, with the Go version from `go.mod` and the Node version
from [the SDK manifest](../../../sdk/typescript/package.json):

```sh
npm ci
npm run build
GOWORK=off go run ./cmd/framedev -author examples/authoring/browser -lockfile package-lock.json -realm examples/authoring/development/realm.mjs
```

Edit `examples/authoring/browser/src/plugins.ts` (for example return
`"Preview: " + title`) and save. JSON events on stdout report each operation, its
commit conclusion and the client's `result`; build and plugin diagnostics go to
stderr. Credentials travel only over the child's private bootstrap pipe.

| Flag | Meaning |
| --- | --- |
| `-author <directory>` | Browser author project; defaults to the working directory |
| `-lockfile <path>` | npm lockfile for build dependencies; defaults to the project's `package-lock.json` |
| `-realm <path>` | Trusted Realm program; defaults to the project's `realm.mjs` with its generated contract projection beside it |
| `-state <directory>` | New private directory for the SQLite authority; the default temporary one is removed after confirmed shutdown |
| `-once` | Build, prepare, query, release and exit |
| `-generate <path>` | Generate the application's TypeScript pipe DTOs and limits without opening state |

While watching, type a command and Enter:

| Command | Result |
| --- | --- |
| `status` | Observe the current or last operation (`callable` means its readiness query succeeded) |
| `reload` | Build now, or join the pending operation |
| `query` | Run one fresh read-only query |
| `quit` | Join the operation, client, child, Host, HTTP server and Store; Ctrl-C and SIGTERM do the same |

`status` emits the operation ID, `observedAt` and `diagnostics` read from each
original owner: refusal details (`expectedRelease`, `useConflict`,
`retainedConflict`, `importFailure`), live `instances` with their close outcome,
`retained` business releases, `realms`, durable `executions` (`approved`,
`handoff`, `released`), Use settlement in `uses`, and sources that failed to read
in `errors`. Status has no update or release authority.

The watcher polls every 300 ms and hashes `src`, `build.mjs`, `package.json`,
`tsconfig.json` and the lockfile. Declare other build inputs relative to the
project:

```json
{
  "framedev": {
    "buildInputs": ["../shared/src", "config/render.json"]
  }
}
```

Directories are read recursively; the state directory is excluded. Each
operation reports `observedInputs`, `toolchain`, `release` and `clientDigest`. A
client-only edit restarts the Realm with the existing release. `src/assets`
serves live query inputs. Restart the session to change the Realm program or its
contract registrations.

## Author project layout

`src/development-contracts.json` registers the exact Host-approved descriptors;
generate it with the TypeScript projection. The build takes one output directory
and writes `manifest.json`, `plugin.mjs` and `client.mjs`; the manifest lists the
bundle as its only artifact. `frame package --source <output> --out plugin.zip`
produces the reported release. The client exports
`openDevelopment(bootstrap, report)` with `prepare`, `query` and `close`; both
reads return JSON in `result`.

`node examples/authoring/development/project.mjs <author-project> <new-directory>`
stages a standalone copy with the build and Realm tools. See the
[image project](../image/README.md) for install and run commands.

## Run a standalone process author project

Copy [the greeting project](process/) to a directory with its SDK installed
(the npm archive for Node, a virtual environment with the wheel for Python) and
run from there on POSIX:

```sh
framedev process -runtime node -entry worker.mjs -contract service.json -query greet -input '"Frame"'
framedev process -runtime python -interpreter .venv/bin/python -entry worker.py -contract service.json -query greet -input '"Frame"'
```

The project has one `worker` unit without imports and one portable service
export (`-export`, `-contract-version` select it); the query must be unary.
Saving checks the entry's syntax and stages those bytes, so bundle local Node
modules into it. A syntax failure leaves the installed worker callable; a
successful update joins the old instance and its exit handoff before preparing
the successor. An explicit `-state` must be a new directory inside the project
so the staged entry can resolve its dependencies.

## Update sequence

1. Capture `Host.Installation("author")` before the build as the expected record.
2. Capture the declaration, module and client from the build output; the Host
   serves the client at its digest URL.
3. `Host.Update` commits against the expected record and returns affected
   instance IDs. An identical release and client reports `unchanged`.
4. The old client closes its queries, seals its Realm and delivers release
   proofs; the coordinator's `Cmd.Wait` is joined. In Chromium the browser closes
   only after those proofs settle.
5. `WaitInstanceRetired` joins every affected instance.
6. A fresh Realm prepares the Units; a successful query produces `callable`.

There is one active operation and one Realm. Cancelling a wait leaves the
operation running; shutdown waits for npm's build instead of killing it.

| Final phase | Meaning |
| --- | --- |
| `unchanged` | Exact no-op; the existing Realm stays prepared |
| `build_failed` | Nothing was dispatched; the previous implementation stays callable |
| `commit_failed` | The Host refused the update, possibly because the expected record is stale |
| `commit_unknown` | No definite commit conclusion; new updates block until the authority recovers |
| `commit_reconciliation_failed` | Committed, but follow-up work failed; recovery is required |
| `retirement_unconfirmed` | Old client, process or instance retirement is unconfirmed; no successor is ready |
| `preparation_failed` | Activation or the first query failed; a corrected candidate replaces the Realm |
| `callable` | The candidate prepared and its query succeeded |

An unconfirmed shutdown emits `shutdown_unconfirmed` and keeps its owners alive;
fix the problem and interrupt again. The example makes no claim of crash recovery,
zero downtime or process-tree containment. Native Go plugins still rebuild and
restart their application.

## Validation

```sh
GOWORK=off go test -race ./cmd/framedev
GOWORK=off node --test examples/authoring/development/workflow.test.mjs
```

The workflow stages each author outside the checkout with a real SDK tarball and
covers lockfile and client-only changes, build failure, overlapping saves,
failed preparation, refused updates during an open Use and confirmed shutdown.
`make test-dev` qualifies the working tree and
`python3 scripts/go-consumer.py --development` uses a committed source archive.

After changing the application DTOs, run `GOWORK=off go generate ./cmd/framedev`.
