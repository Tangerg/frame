# Public author exercises

These paired exercises implement new document plugins with Frame's public APIs.
They are maintained examples and contract tests, not results from independent
third-party authors. Both reuse the document consumer's public contract owner.
Neither calls the document workbench's built-in plugin factories.

| Task                              | Go author                                    | TypeScript author                                     |
| --------------------------------- | -------------------------------------------- | ----------------------------------------------------- |
| FileReader and imported Converter | Actual files and exact source revision       | Actual HTTP source and original AbortSignal           |
| Validator contribution            | Two validators with explicit ordering        | Title validator with public metadata                  |
| Multiple Points                   | One Converter/Validator snapshot and Capture | One snapshot and acquisition for both Points          |
| Resource-valued result            | HTML file View protected by the original Use | HTML Blob URL Acquired handle under the original Use  |
| Cancellation                      | Cancel and join an admitted reader           | Abort and join an active HTTP source body             |
| Partial setup failure             | Missing template after workspace acquisition | Staged Validator and Blob URL followed by setup error |

The Go [native exercise](native/README.md) builds without a database or transport.
The [TypeScript exercise](browser/README.md) uses the real Go Host, SQLite and
authenticated control Bridge through `examples/cmd/authorhost`. Native function values
stay in their original language and execution Realm; contract identity does not
make a native function cross-language callable. The document workbench separately
provides the actual browser-engine/iframe exercise.

The [Buildcheck author](importpolicy/README.md) uses a different set of domain
contracts. The independent module consumer builds it from the installed module
source and tests shared scopes, separate installations and a controlled update.
The [PNG author](image/README.md) runs the shared browser development loop
outside the checkout using its own exact contract and read-only image query.

From the repository root, install dependencies with `npm ci` and run:

```sh
GOWORK=off go test -race ./examples/authoring/native
./scripts/check-browser-workflows.sh
```

The workflow command builds both Go hosts in a temporary directory and runs the
TypeScript author and Happy DOM document suites against loopback HTTP. To run
the document preview and crash-recovery scenarios in a real browser as well,
set `FRAME_CHROME_EXECUTABLE` to an absolute path to a Chromium executable.

For release acceptance, create independent Go and npm projects from these author
sources and use only the exact public Go module and packed npm artifacts. Their
own module files and npm lock must not use workspace replacements or checkout
links. Regenerate contracts from the matching released fixture if needed. Record
the concrete release, commands, materials consulted, errors and corrections,
and measured command durations outside the source tree. Complete author learning
time was not measured during implementation; do not turn a command duration into
an independent author's completion time.

## Native author checks in the Frame checkout

`python3 scripts/go-consumer.py` installs the committed Frame module, creates a
standalone project with its `frame new` command and runs that project's tests.
The generated project includes the [native guide](native/README.md) and the
same acceptance tests as the checkout. The checkout also tests regular-file
and byte limits, cancellation and retirement with an outstanding view.

The [polling example](native/polling_test.go) starts a unit through
`Host.StartUnit` and closes its original `RunningUnit`. Its activation starts
a fixed-delay loop with `setup.Lifetime().Go`. Each callback finishes before
the timer resets. A canceled stop waiter leaves retirement pending and a
second handle joins the original exit. Run the example with
`GOWORK=off go test -race ./examples/authoring/native -run TestAuthoredPolling`.
