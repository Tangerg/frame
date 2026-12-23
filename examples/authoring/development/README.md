# Page program for framedev

[`framedev`](../../../cmd/framedev/README.md) needs a program that runs the page of a
browser project. This is the one that the examples use. It runs the page in Node or,
if `FRAME_CHROME_EXECUTABLE` contains the path of Chromium, in Chromium.

| File | Purpose |
| --- | --- |
| `realm.mjs` | Loads the client of a project and answers the requests of `framedev`. |
| `chromium.mjs` | Does this in Chromium with Playwright. |
| `contracts.generated.ts` | The messages between `framedev` and `realm.mjs`. `go generate ./cmd/framedev` writes it. |
| `project.mjs` | Copies an example to a new directory and makes it a project of its own. |
| `process` | A greeting plugin that runs as a Node process. |

## Start a project of your own

```sh
node examples/authoring/development/project.mjs <example> <new directory>
```

The copy contains the sources of the example, its build script and the page program.
Its `package.json` requires both Frame packages. The
[image example](../image/README.md) shows how to install and run it.

## Test

`make test-dev` runs `framedev` on copies of the examples with the packed npm
packages.
