# Document indexer

A Go Host runs this plugin as a Node process. The plugin imports two services of the
Host: it reads a document with one and writes it to an index with the other. It
exports nothing, so the Host starts it with `Host.Start` and stops it when the index
has the document.

You need npm and a Node version that `engines.node` in the
[SDK manifest](../../sdk/typescript/package.json) allows. Run it on Linux or macOS in
the root of this repository:

```sh
npm ci
npm run build
go run ./examples/document-indexer
```

| File | Contents |
| --- | --- |
| [index.mjs](index.mjs) | The plugin. |
| [contracts.json](contracts.json) | The contracts of both services. The Host and the plugin compute the same digest from them. |
| [main.go](main.go) | The Host: both services, SQLite, the local runner and the program that it approves. |

The services refuse every document except `guide.md`. This limits what the plugin gets
from the Host, not what the process can do: it runs with your privileges.
