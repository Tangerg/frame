# The framedev command

`framedev` builds a plugin project, runs it and sends it a query. Whenever you save,
it replaces the running version. It uses a real Host with a SQLite store, so what an
application would refuse is refused here too.

```sh
go install github.com/Tangerg/frame/cmd/framedev@latest
```

The build and the plugin run with your privileges.

## Develop browser units

You need Node and npm. In this repository, try it with the
[document units](../../examples/authoring/browser/README.md):

```sh
npm ci
npm run build
go run ./cmd/framedev -author examples/authoring/browser \
  -lockfile package-lock.json -realm examples/authoring/development/realm.mjs
```

Change `src/plugins.ts` in the example, save, and look at the next `result`.

A project contains:

| File | Purpose |
| --- | --- |
| `package.json` | Its `build` script gets a directory as argument and writes three files to it: `manifest.json`, the plugin and `client.mjs`. |
| `src/development-contracts.json` | The contracts of the units, written by `WriteRegistrations` of the Go package `runtime/browser/author`. |
| `src/assets` | Optional files for the units. The configuration of each unit has their address in `assetBase`. |
| `realm.mjs` | The program that runs the page. Use [the one of the examples](../../examples/authoring/development/README.md) or [write your own](#run-the-page-yourself). |

- `manifest.json` is the
  [manifest of a release](../../runtime/distribution/README.md#write-a-manifest) of
  browser units. The plugin is its only file, so bundle all dependencies into it.
- `client.mjs` takes the part of the application. It exports
  `openDevelopment(bootstrap, report)`, which returns three functions. `prepare`
  activates units and sends the first query, `query` sends it again, and `close`
  releases everything. The first two return JSON.

A change of `src`, `build.mjs`, `package.json`, `tsconfig.json` or the lockfile starts
a build. Name other files and directories in `package.json`:

```json
{ "framedev": { "buildInputs": ["../shared/src", "config/render.json"] } }
```

| Flag | Meaning |
| --- | --- |
| `-author` | The project. Default: the working directory. |
| `-lockfile` | The npm lockfile. Default: `package-lock.json` of the project. |
| `-realm` | The program that runs the page. Default: `realm.mjs` of the project. |
| `-state` | A new directory for the database and the builds. The default is a temporary one, which is removed at the end. |
| `-once` | Build, query and stop. |

## Develop a process

This does not work on Windows. The plugin is a
[Node module](../../sdk/typescript/src/node/README.md) with one unit, `worker`, which
imports nothing and exports one service. Try it with the greeting example:

```sh
npm ci
npm run build
go install ./cmd/framedev
cp -R examples/authoring/development/process ../greeting
npm pack ./sdk/typescript --pack-destination ../greeting
cd ../greeting
npm install ./frame-sdk-*.tgz
framedev process -entry worker.mjs -contract service.json -query greet -input '"Frame"'
```

| Flag | Meaning |
| --- | --- |
| `-entry` | The module. `framedev` runs a copy of this one file, so bundle other files of the project into it. |
| `-contract`, `-contract-version` | The descriptor of the exported service and its version. Default version: `1`. |
| `-export` | The name of the export. Default: `worker`. |
| `-query`, `-input` | The query to run after each start and its JSON input. It cannot be a stream. |
| `-interpreter` | Default: `node`. |
| `-author`, `-state`, `-once` | As above. `-state` must be in the project, so that the copy finds `node_modules`. |

## While it runs

Type a command and press Enter:

| Command | Effect |
| --- | --- |
| `query` | Sends the query again. |
| `reload` | Builds and replaces the version now. |
| `status` | Shows the last operation and what still holds the replaced version. |
| `quit` | Stops, like Ctrl-C. |

Restart `framedev` after a change of a contract or of `realm.mjs`.

Standard error shows the messages of the build and of the plugin. Standard output has
one JSON object per line:

| `kind` | Meaning |
| --- | --- |
| `operation` | The progress of a build and replacement. |
| `query`, `status` | The answer to a command. |
| `error` | A command failed, or the project could not be read. |
| `closed` | Everything has ended. |
| `shutdown_unconfirmed` | Something has not confirmed its end. Correct the cause and interrupt again. |

An operation with `"complete": true` ended in one of these phases:

| `phase` | Meaning |
| --- | --- |
| `callable` | The new version runs. `result` is the answer to the query. |
| `unchanged` | The build gave the same version, which keeps running. |
| `build_failed` | The previous version keeps running. |
| `commit_failed` | The Host refused the new version, for example because a query was still running. The previous version keeps running. Type `reload` to try again. |
| `preparation_failed` | The previous version is gone, but the new one did not start or did not answer. Correct it and save. |
| `commit_unknown`, `commit_reconciliation_failed`, `retirement_unconfirmed` | The replacement did not finish. Quit and start again. |

## Run the page yourself

`framedev` runs the `-realm` program with Node and exchanges lines of JSON with it.
`framedev -generate <file>` writes the TypeScript types and the size limits of these
messages.

1. The program reads the bootstrap from standard input: the address of the server,
   the credentials of the page and the path of `client.mjs`.
2. It writes `{"documentInProcess": true}`, or `false` if the page runs somewhere
   else, such as in a browser. With `true`, the end of the program also proves the
   end of the page.
3. It loads the client, passes the bootstrap to `openDevelopment` and answers
   requests such as `{"id": 1, "method": "query"}` with the same `id` and a `result`
   or an `error`. The methods are the three functions of the client.
4. After `close` it exits.
