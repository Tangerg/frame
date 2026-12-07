# Immutable releases

This package owns release-byte validation, bounded archive extraction, immutable
content snapshots and read leases. Installation state, trust decisions,
dependency selection and execution remain with the Host and application.

## Store authority

`Open` returns a `Store` value handle to one private directory authority; copies,
Leases and resource drivers share it. The zero handle grants nothing. The
authority holds the open root and an exclusive lock (the directory inode on Unix,
a lock file without write or delete sharing on NTFS), so no second authority can
open the directory while it lives. Operations use root-relative APIs and reject a
changed parent, symlink or replacement root. Startup reclaims only private
abandoned staging and retirement directories. Platforms without the supported
lock fail closed.

`Close(ctx)` seals new operations and joins accepted I/O and all Leases before
releasing the root and lock. Cancelling the wait does not release them; the Store
finishes the close on its own and later callers observe the same result. Close
execution owners before the Store.

## Releases

A release is a single-disk ZIP32 archive with absolute offsets and no comment,
containing `manifest.json` and exactly its listed artifacts. The central directory
is bounded before allocation. The manifest is decoded strictly (unknown,
duplicate or missing members refuse it), so it keeps no schema version.

The release digest is `Manifest.Identity`, covering the canonical manifest and
its artifact inventory. Parsing, verification, publisher policy and cache
inspection all project from the same canonical bytes, so empty optional fields
have one representation. Canonical JSON preserves numeric lexemes and declaration
order; inventory order is normalized. Exact dependency releases belong to the
manifest. A package version is a label, not identity.

Units have typed process variants, browser module entries with their imports,
static resources and contract references; one release may hold all three.
Imports name no InstallationID: the Host supplies providers in a BindingSnapshot.
Every use of a nominal contract across the release must agree on mode and digest,
and `additionalContracts` attests contracts no unit references, such as a Point's
underlying service. Native objects cannot be process imports or exports. A Point
export owns its optional `metadata` JSON beside its `name` and `contract`;
omission and explicit null are distinct identities.

## Sources and validation

- `ReadSourceManifest` reads a bounded build recipe. `Capture` retains its
  measured artifacts and canonical manifest; `Package.Release()`,
  `Package.Open(path)` and `Build` all use that capture even after the source
  changes.
- `VerifyArchive(ctx, path, expected, limits)` validates one captured archive in
  place, optionally pinned to an expected digest, for offline inspection.
- `ImportDirectory` validates a private staging snapshot; `ImportArchive` records
  the captured digest and matches any pin. Both return a Lease holding the
  published release. Network fetching belongs to the consumer.

`Open` requires a `Trust` function that receives the verified `Release`; a
matching digest proves consistency, not publisher trust. Each import checks
policy against its original source once, and a cache hit verifies the same
release and completes any interrupted seal before issuing the lease.
`SignArchiveDigest` and `VerifyArchiveSignature` sign and verify the archive
digest with Ed25519 from that callback. `Lease.Install` rechecks policy against
the original source; `Acquire` only keeps content available to existing
consumers. Withdraw execution authority through Host retirement or scope fencing.

## Filesystem admission

Only regular files with portable ASCII paths are accepted: symlinks, special
files, traversal, absolute or reserved names, duplicates and case aliases are
refused. The manifest declares executability; Unix execute bits must match it and
setuid, setgid and sticky bits are refused, while Windows projects the seal
through read-only attributes. `Limits` bounds entries (including implicit
ancestors, refused before reading the rest of a directory), source and expanded
bytes, manifest bytes and compression ratio. ZIP checksums and artifact hashes
are both verified.

Staging is removed unless atomically published to the read-only
content-addressed cache. On Unix files and directories are sealed and
synchronized leaves-first; publication renames the root, then seals and
synchronizes that inode and the cache parent before the first lease, because
macOS refuses renaming a non-writable directory. Windows flushes data before
setting attributes and uses write-through renames. Readers refuse noncanonical
permissions; reimporting a trusted release revalidates and repairs the whole seal
under admission. Acquire and reads never change permissions.

## Leases and collection

`Acquire` holds a read lease under the Host's Admission. `Read` returns verified
detached bytes and `Executable` a verified declared executable while the lease
lives; the process runner snapshots its own copy before spawn. Every read checks
size, digest and executability from one physical file. Read-only permissions are
not a cryptographic proof.

`Remove` enters the same admission, checks active leases and the application's
retention query and treats storage errors, recovery or cancellation as refusal.
Collection changes the root's mode only after excluding every claim, restores it
if withdrawal fails and unseals descendants after leaving the public namespace.
Copies of a Lease share one claim; a closed Lease keeps only its detached
declaration and cannot keep the Store alive.
