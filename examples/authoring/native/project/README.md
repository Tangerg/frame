# Native document plugin

This project contains Frame's native document author example and its acceptance
tests. It imports the published Frame module, which includes the document
contracts.

```sh
go mod tidy
go test -race ./...
```

`Plugin` publishes file reading, uppercase conversion and validation.
`Open` assembles the Host from the source directory, work directory and
expected template revision. The plugin revision is derived from the embedded
implementation sources. Borrow the original view through `WithReader` and
release it through `Close`.

The tests install the plugin, convert and read real files, and verify cleanup
after both successful and failed preparation. The project depends on the
coordinated Frame module version specified by `go.mod`.
