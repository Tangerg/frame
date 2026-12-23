# Plugin examples

| Example | Runs in | Shows |
| --- | --- | --- |
| [Native document plugin](native/README.md) | The Go application | Imports, points with several providers, and a result that stays open while it is read. |
| [Import policy](importpolicy/README.md) | The Go application | A plugin in a module of its own, for a point of another application. |
| [Text inspector](remote/README.md) | A server | A service over mutual TLS that calls back an import from the Host. |
| [Document units](browser/README.md) | A browser page | The same document contracts in TypeScript, and the page that uses them. |
| [PNG inspector](image/README.md) | A browser page | A project outside this repository with a contract of its own. |
| [Page program and greeting](development/README.md) | `framedev` | The files that you need to develop with [`framedev`](../../cmd/framedev/README.md), and a plugin that runs as a Node process. |

The native plugin and the document units use the contracts of the
[document workbench](../document/README.md).
