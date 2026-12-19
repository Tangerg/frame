# Public author exercises

These paired exercises implement new document plugins with Frame's public APIs
and reuse the document consumer's public contracts.

| Task                              | Go author                                    | TypeScript author                                     |
| --------------------------------- | -------------------------------------------- | ----------------------------------------------------- |
| FileReader and imported Converter | Actual files and exact source revision       | Actual HTTP source and original AbortSignal           |
| Validator contribution            | Two validators with explicit ordering        | Title validator with public metadata                  |
| Multiple Points                   | One Converter/Validator snapshot and Capture | One snapshot and acquisition for both Points          |
| Resource-valued result            | HTML file View protected by the original Use | HTML Blob URL Acquired handle under the original Use  |
| Cancellation                      | Cancel and join an admitted reader           | Abort and join an active HTTP source body             |
| Partial setup failure             | Missing template after file service import   | Staged Validator and Blob URL followed by setup error |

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
DOM document suites over loopback HTTP; `FRAME_CHROME_EXECUTABLE` adds Chromium.
