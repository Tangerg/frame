# The frame command

`frame` creates plugin projects, generates contract types, and builds and checks
releases:

```sh
go install github.com/Tangerg/frame/cmd/frame@latest
```

`frame <command> -h` lists the flags of a command.

## Create a project

```sh
frame new --out ../word-count --module example.org/word-count
cd ../word-count
go mod tidy
go test -race ./...
```

The project contains a native plugin and a test that installs it in a Host and
calls it. `--version` selects another version of Frame. To use a local checkout of
Frame, run `go mod edit -replace github.com/Tangerg/frame=<path>` before
`go mod tidy`.

## Generate contract types

`frame contract` generates Go and TypeScript types, and `frame contract diff`
compares two versions of a contract. See
[contract tools](../../sdk/go/contractgen/README.md).

## Build a release

```sh
frame package --source dist --out plugin.zip
```

The directory needs a [`manifest.json`](../../runtime/distribution/README.md#write-a-manifest)
and the files that it lists. The command does not compile anything and does not
overwrite an archive. It prints the digest of the archive and of the release. If the
manifest is not in the source directory, name it with `--manifest`.

## Check a release

```sh
frame inspect plugin.zip --format text
frame verify plugin.zip --digest <archive digest>
frame verify plugin.zip --policy policy.json
frame verify plugin.zip --publisher-key publisher.pem --signature plugin.sig
```

Both commands check that the archive is complete and print what it contains. They
run no plugin code. Whether a Host can use the release depends on its drivers and
its other installations, so only that Host can tell.

`verify` can also check where the archive comes from:

| Option | Requirement |
| --- | --- |
| `--digest` | The archive has this digest. |
| `--policy` | The file lists the digest: `{"allowedArchiveDigests": ["<archive digest>"]}` |
| `--publisher-key`, `--signature` | `distribution.SignArchiveDigest` made the signature with the matching Ed25519 key. Get the public key from a source that you trust. |

`publisherTrust` in the report is `pinned_archive` after a policy check,
`signed_archive` after a signature check and otherwise `not_assessed`.

## Errors

A command that fails prints a JSON object with a `code` and a `message` to standard
error and exits with status 1.
