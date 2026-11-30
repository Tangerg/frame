# Python document authoring

This example consumes the installable `tangerg-frame` package. Its Python
standard-library `html.parser.HTMLParser` extracts visible document text and
headings; `unicodedata` normalizes text and counts Unicode words, and `hashlib`
produces the text digest. Script and style contents are excluded. This is a
text extraction example, not an HTML sanitizer or browser DOM implementation.

The `analyze` query accepts HTML and returns text, character and word counts,
headings and a SHA-256 digest. The `replace` command accepts a document name and
HTML, extracts its text, and invokes exactly the `documents` import approved by
the Go Host. The relay preserves `context.command_id` unchanged. The host store
owns persistence, deduplication and reconciliation. Python performs no provider
lookup and does not retry commands after cancellation or lost responses.

The two JSON descriptors are the domain-owned declarations shared by Python and
the Go example consumer. Frame's generated runtime profiles own the portable
schema and wire semantics. The plugin exports `document` and imports one store
under `documents`; optional or extra providers are not accepted by this example.

Build and verify from the Frame repository root:

```sh
python3 scripts/check-python-sdk.py
```

The check requires Python 3.12+, the Go version declared by `go.mod`, and network
access to the Python package index for the fixed build tools and runtime
dependencies. It builds a real wheel, installs it and its dependencies into a
fresh virtual environment, then copies this example outside the checkout and
starts that installed interpreter. All Python tests and the real Go Host test
use that installation. The Host freezes an exact native Go store provider;
Python runs as an actual child over stdin/stdout, including nested command calls,
cancellation propagation and process-loss outcome uncertainty. The test's
execution owner joins the original `exec.Cmd.Wait` before releasing the child.
It does not replace the durable local runner's independent Unix-socket tests.

For application integration, configure the managed process driver's `Source`
with the installed Python executable and absolute `plugin.py` argument, then
publish the matching `python-document` unit and bind the `documents` slot to
your registered store. Runtime credentials and application storage policy
belong in that source/store configuration, not in portable descriptors. Protocol
stdout is reserved for Frame; use stderr for application diagnostics.

The `headings` query consumes HTML sections from the approved store's streaming
`scan` query. It emits matching headings as each section arrives and returns
the store's revision together with the count. The original consumer's
acknowledgement controls both legs of this relay. The installed-wheel test
holds that acknowledgement while issuing an independent query, rejects an
invalid section and cancels a stream without closing the peer.
