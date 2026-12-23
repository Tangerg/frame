# Native document plugin

This Go plugin has three units for the contracts of the
[document workbench](../../document/README.md):

| Unit | Shows |
| --- | --- |
| `files` | A resource. The unit holds its source directory open until it ends. |
| `converter` | An import. The unit reads its template and the documents with the file reader. Its setup fails if the template is missing or does not contain `{{content}}` exactly once. |
| `validation` | Two providers of the same point. |

[plugins.go](plugins.go) contains the units. The revision of the plugin is the digest
of its source files, see [release.go](release.go).

[workflow.go](workflow.go) is the application. It converts a document and keeps the
HTML in a temporary file, which belongs to the Use of the plugin:

```go
workbench, err := native.Open(ctx, native.Configuration{SourceDirectory: source, Template: template}, temporary)
if err != nil {
	return err
}
defer workbench.Close(ctx)
prepared, err := workbench.Prepare(ctx)
if err != nil {
	return err
}
view, err := prepared.Acquire(ctx, owner, reference)
if err != nil {
	return err
}
readErr := view.WithReader(ctx, func(_ context.Context, reader io.Reader) error {
	_, err := io.Copy(output, reader)
	return err
})
return errors.Join(readErr, view.Close(ctx))
```

Use the reader only in its callback. `Close`, or the end of `owner`, waits for the
readers and removes the file. `view.Report()` still works afterwards.

Run the tests with `go test -race ./examples/authoring/native`.
