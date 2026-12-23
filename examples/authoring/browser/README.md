# Document units in TypeScript

These browser units provide the contracts of the
[document workbench](../../document/README.md). The project also contains the page
that uses them.

| File                | Contents                                                                                                                                          |
| ------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------- |
| `src/plugins.ts`    | The units: a file reader, a converter that imports it, and a validator. `partial` fails on purpose, so that a test can see its Blob URL released. |
| `src/client.ts`     | The page: it connects to the Host, prepares units and sends a query.                                                                              |
| `src/conversion.ts` | The query: it chooses a converter and the validators, converts a document and returns a Blob URL, which closing the result revokes.               |
| `src/contracts.ts`  | The TypeScript types of the contracts.                                                                                                            |
| `build.mjs`         | Bundles the units and the page, and writes the [manifest](../../../runtime/distribution/README.md#write-a-manifest) of the release.               |

The contracts come from the Go types of the workbench. After a change run
`go generate ./examples/cmd/authorhost`.

## Run

Develop with [`framedev`](../../../cmd/framedev/README.md#develop-browser-units), or
build a release of the units:

```sh
npm ci
npm run build
npm run build --workspace @frame/example-author-browser
go run ./cmd/frame package --source examples/authoring/browser/dist --out document-units.zip
```

## Test

`./scripts/check-browser-workflows.sh` runs the page in Node against `authorhost`, a
real Host with SQLite that serves this project.
