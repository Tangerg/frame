# Frame author tools

## Create a native author project

```sh
frame new --out ../document-plugin --module example.org/document-plugin
cd ../document-plugin
go mod tidy
go test -race ./...
```

The command creates a new directory from the embedded native author example
and its Host acceptance test. The original example supplies those source files.
The generated module consumes the public Frame dependency. The dependency and Go
versions come from the tool's generated release metadata; `--version v0.x.y`
selects another published or locally distributed candidate. Project creation
does not fetch dependencies or execute plugin code.

The template has one native document workflow: file imports, conversion,
validation contributions, an owned output and failed-setup cleanup. Browser
development uses the separate `framedev` application. There is no template
registry, project manifest or general deployment configuration.

## Package and project contracts

`frame package` builds an immutable archive from an existing source manifest and
its declared files. It does not compile a plugin. `frame contract` generates
consumer projections from a published capability descriptor.
`frame contract diff --before old.json --after new.json` reports exact descriptor
changes and their proven effect on the old caller.

## Inspect and verify an archive

```sh
frame inspect plugin.zip
frame inspect plugin.zip --format text
frame verify plugin.zip --digest <archive-sha256> --format text
frame verify plugin.zip --policy publisher-policy.json
frame verify plugin.zip --publisher-key publisher.pem --signature plugin.sig
```

Both commands verify the archive layout, manifest declarations and artifact
inventory, including paths, sizes, digests and executable flags. They return the
archive digest and the release identity derived from its manifest. The default
JSON report also includes that verified manifest; text summarizes the same result
and lists its units.

The report separates the evidence available from an archive from decisions that
require an application Host:

| Field | Meaning |
| --- | --- |
| `integrity: verified` | The archive and its declared contents passed distribution validation. |
| `hostProfileSupport: not_assessed` | No host drivers or compiled native implementations were supplied. |
| `hostBinding: not_assessed` | No installed candidates were planned; required imports, ambiguity and exact provider selection remain for the Host. |
| `publisherTrust: not_assessed` | No publisher policy was applied. A matching `--digest` alone does not change this. |
| `publisherTrust: pinned_archive` | This archive's digest matched the explicit policy's allowlist. |
| `publisherTrust: signed_archive` | The archive signature matches the application's pinned Ed25519 public key. |
| `execution: not_authorized` | The command granted no execution authority and ran no plugin code. |

`hostBinding` reports the tool's coverage, not whether any particular Host can
bind the release. An intact archive may require a missing provider or a custom
execution profile. Contract references in a manifest do not prove native Go type
compatibility, handler behavior, or runtime availability. Inspect and verify do
not call native setup functions, custom archive validators, selection functions,
language imports or plugin factories to fill those gaps.

The digest policy accepts `allowedArchiveDigests`. For signed releases, supply
a separately trusted PKIX public key in PEM format and the detached bytes from
`distribution.SignArchiveDigest`. Applications select trust policy and apply
Host admission before executing code.

An invalid archive, mismatched digest or rejected policy returns an error without
a success report. Errors retain the command's versioned JSON diagnostic on
stderr, including when `--format text` was requested. Output failures remain
operational errors; they do not relabel an intact archive as invalid.
