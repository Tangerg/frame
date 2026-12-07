# Python document authoring

This example consumes the installable `tangerg-frame` package. The standard
library's `HTMLParser` extracts visible text and headings (excluding script and
style), `unicodedata` normalizes and counts words and `hashlib` digests the text.
It is a text extractor, not a sanitizer.

- `analyze` returns text, character and word counts, headings and a SHA-256
  digest.
- `replace` extracts a document's text and calls exactly the `documents` import
  the Go Host approved, preserving `context.command_id`. The store owns
  persistence and reconciliation; Python never retries.
- `headings` relays the store's streaming `scan`, emitting matching headings per
  section and returning the store revision with the count; the consumer's
  acknowledgement paces both legs.

The two JSON descriptors are the domain declarations shared with the Go consumer.
The plugin exports `document` and imports one store under `documents`.

```sh
python3 scripts/check-python-sdk.py
```

The check needs Python 3.12+, the Go version in `go.mod` and package-index
access. It installs a real wheel into a fresh environment, copies this example
outside the checkout and runs the Python tests and a real Go Host test over
stdio: nested commands, cancellation, held stream acknowledgements, invalid
sections and process-loss uncertainty, with `exec.Cmd.Wait` owning exit.

To integrate, point the managed driver's `Source` at the installed interpreter
and the absolute `plugin.py`, publish the `python-document` unit and bind
`documents` to your store. Credentials belong in that configuration; stdout is
reserved for Frame.
