# Document workbench

This application converts Markdown files to HTML, validates the result and shows it
in a browser. The file reader, the converter and the validator are native Go plugins.
The preview is a browser unit and its style sheet a static resource. SQLite stores
the installations and the tasks, so both survive a restart.

## Convert a document

```sh
mkdir -p /tmp/frame-documents
printf '# Hello\nSome text.\n' > /tmp/frame-documents/hello.md
go run ./examples/cmd/document \
  -documents /tmp/frame-documents -state /tmp/frame-document-state \
  -document hello.md -task first -command convert
```

The command prints the task as JSON. `-command queue` only stores a task,
`-command run -task <id>` runs a stored one and `-command status -task <id>` shows
it. Without `-task`, `convert` and `queue` choose an ID.

## Open the workbench

```sh
npm ci
npm run build
npm run build --workspace @frame/example-document-web
go run ./examples/cmd/document -command serve \
  -documents /tmp/frame-documents -state /tmp/frame-document-state \
  -web examples/document/web/dist
```

1. Open <http://127.0.0.1:8088> and enter the token from
   `/tmp/frame-document-state/application-token`.
2. Choose **Connect preview** and then **Convert and preview**.
3. Before you leave the page choose **Release preview**. Then **Reload page** gives
   you a new one.

If the server has restarted, choose **Reconnect**. The old page can only finish now,
so continue with step 3.

If the page says that the server could not complete a request, look in the terminal of
the command. It shows the reason.

If you close a page before its release, the application cannot know whether its preview
has ended. From the next start on it therefore refuses new tasks, also from the command
line. Open the workbench, make sure that no other page is open, and choose **Other pages
are closed**, which appears below the error.

## Tasks

A task stores the digest of its document and the exact plugin releases that convert
and validate it. They cannot be replaced or removed before the task has ended.

| State | Meaning |
| --- | --- |
| `queued` | The task has not started. |
| `unsettled` | The task has started, but no result is stored. |
| `publishing` | The result is stored. The published file is not confirmed. |
| `completed`, `failed`, `cancelled` | The task has ended. |

A task that has started but not ended also has a `runStatus`:

| Run status | Meaning |
| --- | --- |
| `active` | It is running. |
| `settlement_pending` | The result could not be stored. Run the task again to store it. |
| `outcome_unknown` | Nobody knows how the run ended, for example because the application stopped. A conversion never runs twice, so cancel the task. |

- If you queue the same ID and path again, you get the stored task. Another path is a
  conflict.
- If you run a task that has ended, you get its stored result.
- A task fails if its document has changed since it was queued.

## Replace the converter

Open **Converter update**, select a revision and choose **Start update**. New tasks
are refused until the update has ended.

| Phase | Meaning |
| --- | --- |
| `applying` | The Host replaces the installation. |
| `blocked` | Something still needs the old revision, and the page lists it. End those tasks and choose **Continue update**. |
| `retiring` | The new revision is installed. The old instances are ending. |
| `checking` | The new revision converts the current **Document path** as a test. |
| `ready` | The new revision is in use. |
| `failed` | The update has ended with an error. Unless the status shows `notCommitted`, start another update before you queue tasks. |

## Publish the result

With `-publications <directory>` a new task also writes its HTML to a file in that
directory, and the page offers **Download HTML** instead of the preview. A document
with diagnostics is not published, and its task fails.

If the application stopped while it was publishing, run the task again with the same
directory. It completes if the file is there. Otherwise it stays `publishing`,
because the file is never written a second time. `.frame-publisher` identifies the
directory. Move it together with the files.

## Where to look in the code

| Code | Shows how to |
| --- | --- |
| [contracts.go](contracts.go) | Define contracts and points, and choose among providers. |
| [plugins.go](plugins.go), [files.go](files.go) | Write native plugins with imports, configuration and resources. |
| [app.go](app.go) | Open, restore and close a Host with SQLite, stored releases and a browser bridge. |
| [tasks.go](tasks.go), [task_run.go](task_run.go) | Store chosen providers with your own data and use them later. |
| [converter_update.go](converter_update.go) | Replace a plugin and wait for its old instances. |
| [assets.go](assets.go) | Build a release, trust it and serve its modules. |
| [http_operations.go](http_operations.go) | Generate the TypeScript types and requests of an HTTP API. |
| [web/src](web/src) | Connect a page, mount a browser unit and release it. |

After a change of the HTTP operations run `go generate ./examples/cmd/document`.

## Test

```sh
go test -race ./examples/document ./examples/cmd/document
./scripts/check-browser-workflows.sh
```
