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

The Go [native exercise](native/README.md) needs no database or transport; the
[TypeScript exercise](browser/README.md) uses the real Go Host, SQLite and Bridge
through `examples/cmd/authorhost`. The [Buildcheck author](importpolicy/README.md)
uses other contracts and is built from the installed module by the independent
consumer; the [PNG author](image/README.md) runs the browser development loop
outside the checkout.

```sh
npm ci
GOWORK=off go test -race ./examples/authoring/native
./scripts/check-browser-workflows.sh
```

The workflow script builds both Go hosts and runs the TypeScript author and Happy
DOM document suites over loopback HTTP; `FRAME_CHROME_EXECUTABLE` adds real
browser preview and crash-recovery scenarios. For release acceptance, build
independent projects from these sources with only the public module and packed
npm artifacts, and record release, commands and durations outside the tree.

The [polling example](native/workflow_test.go) starts a unit with
`Host.StartUnit`, runs a fixed-delay loop through `setup.Lifetime().Go` and shows
that a cancelled stop waiter leaves retirement pending while a second handle
joins the exit.
