# Frame author tools

## Create a native author project

```sh
frame new --out ../document-plugin --module example.org/document-plugin
cd ../document-plugin
go mod tidy
go test -race ./...
```

The command writes an SDK-only native service, a Host acceptance test that calls
its word counter through a scoped Use, and a README. Dependency and Go versions
come from the tool's metadata; `--version v0.x.y` selects another candidate. From
an unreleased checkout, run `go mod edit -replace
github.com/Tangerg/frame=/absolute/path/to/frame` before `go mod tidy`.

## Package and project contracts

`frame package` builds an immutable archive from a source manifest and its
declared files without compiling anything. `frame contract` generates consumer
projections from a published descriptor, and `frame contract diff` reports
[compatibility](../../sdk/go/contractgen/README.md).

## Inspect and verify an archive

```sh
frame inspect plugin.zip
frame inspect plugin.zip --format text
frame verify plugin.zip --digest <archive-sha256> --format text
frame verify plugin.zip --policy publisher-policy.json
frame verify plugin.zip --publisher-key publisher.pem --signature plugin.sig
```

Both verify the layout, manifest and artifact inventory (paths, sizes, digests,
executable flags) and return the archive digest and release identity. The JSON
report includes the manifest; text summarizes it with its units. The report
separates archive evidence from decisions that need a Host:

| Field | Meaning |
| --- | --- |
| `integrity: verified` | The archive and its declared contents passed distribution validation. |
| `hostProfileSupport: not_assessed` | No host drivers or compiled native implementations were supplied. |
| `hostBinding: not_assessed` | No installed candidates were planned; required imports, ambiguity and exact provider selection remain for the Host. |
| `publisherTrust: not_assessed` | No publisher policy was applied. A matching `--digest` alone does not change this. |
| `publisherTrust: pinned_archive` | This archive's digest matched the explicit policy's allowlist. |
| `publisherTrust: signed_archive` | The archive signature matches the application's pinned Ed25519 public key. |
| `execution: not_authorized` | The command granted no execution authority and ran no plugin code. |

`not_assessed` fields describe the tool's coverage, not whether a Host can bind
or run the release; no setup, validator, selection or plugin code is called. The
digest policy accepts `allowedArchiveDigests`; signed releases need a separately
trusted PKIX PEM key and the detached bytes from `distribution.SignArchiveDigest`.

An invalid archive, mismatched digest or rejected policy fails without a success
report and writes the versioned JSON diagnostic to stderr, even with `--format
text`. Output failures stay operational errors and never mark an intact archive
invalid.
