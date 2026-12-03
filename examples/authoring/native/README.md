# Authoring a native document plugin

Run this example's end-to-end author workflow from the repository root:

```sh
GOWORK=off go test -race ./examples/authoring/native
```

The plugin in [plugins.go](plugins.go) uses contracts published by the
[documents host](../../document/contracts.go). Its three units provide file
access, conversion, and validation. Each unit declares a typed token for every
import or export and uses that token during preparation:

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

The snippet leaves the application's converter factory to the author. The
complete example loads and validates a template, acquires its temporary
workspace with `AcquireResource`, and returns the actual converter. Frame
reserves cleanup capacity before invoking the opener and publishes the staged
value only after final admission.

The [workbench](workflow.go) selects a converter and validators from a single
Point snapshot. Their implementations remain protected while a document view is
open. The workbench owns source revisions, file limits, validation policy and
the resulting report. The behavioral tests cover cancellation, cleanup after
partial preparation, changing sources, and retirement with an outstanding view.

Each view reader calls `Use.Enter` before accessing the file. The returned work
keeps the original providers alive and checks the original scope even before an
asynchronous fence notification closes the Use. File cleanup is reserved before
creation; a previously removed temporary path does not invalidate a completed
file close.
View handles share a private file owner. Copying or replacing a caller's handle
cannot change the cleanup retained by its original Use or leave the file behind
after that Use confirms release.

The installed `frame new` embeds the native implementation and its acceptance
test from this package. They import only public Frame packages. The author owns its regular-file and
byte-limit policy; the Unix opener refuses a FIFO without waiting for a writer.
The release digest includes the plugin implementation and its platform-specific
source policy. The external-consumer check in `scripts/go-consumer.py` installs
`frame` from the committed module artifact, runs `frame new` and tests the
resulting independent module. [consumer_test.go](consumer_test.go) uses
the author's public entry points to install the real plugin, convert
and read a document, close the view and retire its providers. A missing-template
case verifies that partial preparation removes the original workspace before a
corrected configuration can be activated. These same acceptance tests run in the
repository.

Run that check from a committed checkout:

```sh
python3 scripts/go-consumer.py
```

The module version defaults to the committed SDK manifest. `--version` changes
the temporary proxy label, not the commit being checked. The output identifies
the exact committed `HEAD`; uncommitted edits require a new candidate before
this check can verify them.

## Long-lived polling

[polling_test.go](polling_test.go) is an executable authoring example for
a unit with no exports. Its activation starts a fixed-delay loop with
`setup.Lifetime().Go(setup.Lifetime().Context(), ...)`. A timer is reset only after the current
callback finishes, so slow callbacks neither overlap nor accumulate catch-up
work. The application receives a callback failure separately from retirement.

The example starts the unit through `Host.StartUnit` and closes it through its
original `RunningUnit`. A canceled stop waiter leaves retirement pending while
the callback is still working. Another copy of the same handle joins that
original exit. `testing/synctest` advances the clock and checks these boundaries
without wall-clock delays. Run it with:

```sh
GOWORK=off go test -race ./examples/authoring/native -run TestAuthoredPolling
```

This loop belongs to the example. It adds no scheduler or parallel completion
state, and is not part of the document plugin's embedded release sources or the
copied production author implementation.
