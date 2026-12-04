# Native document plugin

`Open` returns a Workbench value bound to its Host and output directory.
`workbench.Host()` and `workbench.Contracts()` expose its plugin integration points.

Run the document workbench acceptance tests in this directory.

```sh
go test -race .
```

The plugin in [plugins.go](plugins.go) publishes file reading, uppercase
conversion and validation through the Frame document contracts. Each unit
declares its import and export tokens before setup. The converter uses them as
follows.

```go
files := framehost.Required("files", contracts.Files)
upper := framehost.Offer("uppercase", contracts.Converters)
unit := framehost.Unit{
    Declaration: framehost.UnitDeclaration{
        ID: "converter", Profile: framehost.NativeGo,
        Imports: framehost.Imports(files), Exports: framehost.Exports(upper),
    },
    Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
        reader, err := files.Get(setup)
        if err != nil {
            return nil, err
        }
        return []framehost.ExportValue{
            upper.Value(document.ConverterMetadata{Format: "text"}, makeConverter(reader)),
        }, nil
    },
}
```

The complete converter loads and validates a template. It reserves cleanup
capacity with `AcquireResource` before opening its temporary workspace.
Its release digest covers its embedded implementation sources.

`Open` in [workflow.go](workflow.go) assembles a Host from the source
directory, work directory and expected template revision. The workbench selects
a converter and validators from one Point snapshot. Borrow the resulting view
through `WithReader` and release it through `Close`. Each reader enters its
original Use and keeps the providers alive until the callback returns.

[The acceptance tests](consumer_test.go) install the plugin, convert and read
a real file, close its view and retire its providers. A missing template exercises
partial-setup cleanup and recovery after the configuration is corrected.
