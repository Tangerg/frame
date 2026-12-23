# Plugin releases

Package `distribution` builds, verifies and stores plugin releases. A release
never changes, and its digest identifies it. Where releases come from, whom to
trust and what to install are decisions of the application.

## Write a manifest

A release consists of a `manifest.json` and the files that it lists:

```json
{
  "package": "example.org/word-count",
  "version": "v1.0.0",
  "artifacts": [
    { "path": "bin/linux-amd64/word-count", "executable": true },
    { "path": "bin/windows-amd64/word-count.exe", "executable": true }
  ],
  "units": [
    {
      "id": "counter",
      "profile": "local-process",
      "variants": [
        { "os": "linux", "arch": "amd64", "path": "bin/linux-amd64/word-count" },
        { "os": "windows", "arch": "amd64", "path": "bin/windows-amd64/word-count.exe" }
      ],
      "exports": [
        {
          "name": "counter",
          "contract": {
            "name": "example.org/word-counter",
            "version": "1",
            "digest": "<contract digest>",
            "kind": "service",
            "mode": "portable"
          }
        }
      ]
    }
  ]
}
```

The profile decides what else a unit contains:

| Profile | Contents |
| --- | --- |
| `local-process` | `variants`: one program for each platform. Contracts must be portable. |
| `browser-js` | `module`: the entry file, and what its import specifiers refer to. |
| `static-resource` | `resources`: files that consumers read through native exports. No imports. |
| `native-go` | Nothing. The application supplies the code when it installs the release. |

- An export of a point can carry `metadata`.
- Units that mention the same contract must agree on its digest, kind and mode.
  `additionalContracts` lists contracts that no unit mentions, such as the service
  behind a point.
- `dependencies` names other releases by their digest. The Store does not install
  them.
- `requestedCapabilities` tells the application what a unit asks for. It grants
  nothing.
- `version` is a label. Only the digest identifies a release.

A path must work on every platform: use only printable ASCII characters without
spaces, avoid the characters and names that Windows reserves, and do not let two
paths differ only in upper and lower case. Symbolic links and special files are
refused.

## Build a release

`frame package` builds an archive from a source directory. In Go, read the
manifest with `ReadSourceManifest` and pass it to `Build`. The source manifest can
leave out the size and digest of a file. The same content gives the same archive.

`Capture` reads a release into memory instead, and later changes of the directory
do not affect it.

## Verify and trust

`VerifyArchive` checks an archive without a Store. It proves that the content is
complete, not who made it. That is what the `Trust` function of the Store is for:
it receives the source and the verified release of every import, and again when the
release is installed. To check a publisher, compare the archive digest with a list
or call `VerifyArchiveSignature` with a key that did not come with the archive.

## Store and install

`Open` creates a Store in a private directory, which no other Store can have open.
It needs the `Admission` of the Host, a `Trust` function and a `Retained` function
that tells whether the application still needs a release.

1. `ImportArchive` or `ImportDirectory` verifies a release, stores a read-only copy
   and returns a `Lease`. To allow only one archive, pass its digest.
2. `Lease.Install` installs the release in the Host.
3. Close the `Lease`.

`Acquire` returns a `Lease` for a stored release, for example to run its program.
Every read through a Lease verifies the file again. `Remove` refuses a release that
has an open Lease or that `Retained` still needs.

`NewResourceDriver` returns the driver for `static-resource` units. Close the Host
before the Store, because `Close` waits for all Leases.

## Limits

| Limit | Default |
| --- | --- |
| `MaxArchiveBytes` | 256 MiB |
| `MaxExpandedBytes` | 512 MiB |
| `MaxManifestBytes` | 4 MiB |
| `MaxEntries` | 10,000 files and directories |
| `MaxCompressionRatio` | 200 |
