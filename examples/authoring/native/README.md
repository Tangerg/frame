# Native document plugin

`Open` returns a Workbench value bound to its Host and output directory.
`workbench.Host()` and `workbench.Contracts()` expose its plugin integration points.

Run the document workbench acceptance tests in this directory.

```sh
go test -race .
```

The [native plugin](plugins.go) exports a file reader, an uppercase converter
and two validators. Its release identity covers the embedded implementation.
Use `document.AcquireFileReader` in the file unit's setup to bind the source
directory to that instance. The reader verifies every requested revision.

The converter imports that reader with `framehost.Required`. Setup checks the
template revision and captures the text around its single `{{content}}` slot.
A missing template fails the converter and releases its hold on the file
service. Changing the template requires a new configuration with its revision.

## Reading the result

Pass `Configuration{SourceDirectory: source, Template: templateRef}` and an
existing output directory to `Open`. The workbench selects a converter and
validators from one Point snapshot.

```go
prepared, err := workbench.Prepare(ctx)
if err != nil {
    return err
}
view, err := prepared.Acquire(ctx, owner, reference)
if err != nil {
    return err
}
report := view.Report()
fmt.Println(report.Source.Path, report.Title, report.Diagnostics)
readErr := view.WithReader(ctx, func(_ context.Context, reader io.Reader) error {
    _, err := io.Copy(output, reader)
    return err
})
return errors.Join(readErr, view.Close(ctx))
```

`Report` holds metadata. HTML lives in one temporary file owned by the Use.
Keep the reader inside its callback. Each borrow starts at byte zero and
keeps the original providers alive until the callback returns. Closing the
View or its owner waits for active readers and closes the file. The metadata
remains available after close.
