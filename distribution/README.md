# Immutable releases

This package owns release-byte validation, bounded archive extraction, immutable
content snapshots and read leases. Installation state, trust decisions, dependency
selection and execution remain with the Host and application.

`Open` returns a `Store` value handle to one private directory authority. Copies,
issued Leases and resource drivers retain that authority when the caller replaces
its handle. The zero handle grants no access and its `Close` releases nothing.
The authority owns an open directory root and an exclusive lock. Unix locks the
directory inode. Windows NTFS holds the original lock file without write or
delete sharing. A second process or authority cannot open the same original directory while
its owner is alive. Operations use root-relative filesystem APIs and reject a
changed canonical parent, symlink or replacement root. Startup reclaims only
private abandoned staging and retirement directories after obtaining that lock.
`Close(ctx)` seals new operations and joins accepted I/O and all original Leases
before releasing the root and lock. Cancelling a caller's wait does not release
those protections. The Store continues its original close after that wait ends;
once accepted I/O and the final Lease have exited, it releases the directory lock
without another `Close` call. Later callers observe that same close result.
Consumers close their execution owners before the Store. Platforms without the
supported directory lock fail closed rather than claiming exclusive ownership.

A release is a single-disk ZIP32 archive with absolute directory offsets and no archive comment. Its physical central directory is bounded before entries are allocated. It contains a `manifest.json` and
exactly its listed artifacts. The manifest is decoded strictly: an unknown,
duplicate or missing member refuses the release, so no schema version is kept. `Build` computes artifact sizes and SHA-256 digests
from the declared source files, archives the canonical manifest and returns its
detached `Release` projection. The release digest is `Manifest.Identity` and
covers the canonical manifest and its artifact inventory. Parsing, verification,
publisher policy and cache inspection project a manifest from those same
canonical bytes. Empty optional fields therefore have one representation.
Canonical JSON preserves numeric lexemes and declaration order; artifact inventory
order is normalized. A package version is a human-facing label, not byte identity.

Exact dependency releases belong to the canonical manifest, so changing a
dependency changes the release identity. The package command accepts no separate
dependency file.

The manifest contains independent Units with typed process variants, browser module
entries and their module imports, static resources and contract references.
One release may contain all three. Pure resources need no methods or process. A
release import does not invent an InstallationID; the Host later supplies exact
providers in a BindingSnapshot. Each import and export declares its exact contract.
Across the release, every use of a nominal kind, name and version must agree on
the mode and digest. A publisher can attest an otherwise unreferenced contract,
such as a Point's underlying service, in `additionalContracts`.

To migrate a source manifest, remove the old top-level `contracts`. Move only
entries absent from every unit's imports and exports to `additionalContracts`.
Rebuild the archive, verify the new digest, update dependent release pins and
obtain publisher approval and signatures for the rebuilt artifact.

Native objects cannot be declared as process imports or exports.

A Point export owns its optional `metadata` JSON value next to its `name` and
`contract`. Omission and explicit JSON null have distinct release identities.
The static resource driver publishes that value with the same export. To rebuild
an older package with a top-level `contributions` array, match each entry to its
unit and export and move the metadata there, preserving number spellings. The
export name identifies the member. Give genuinely distinct members distinct
exports before rebuilding. Remove the old array, run `frame package` and
`frame verify`, then approve and sign the rebuilt release as required by the
application. Keep original signed archives with their original pins.

## Sources and validation

`ReadSourceManifest` reads a build recipe with a bounded size. `Capture`
measures its artifacts and retains their bytes and canonical manifest together.
`Package.Release()` returns the measured inventory and digest. Each
`Package.Open(path)` reads the original capture even after the source changes.
`Build` writes the deterministic archive from the same capture.

`VerifyArchive(ctx, path, expected, limits)` returns the archive digest and
validated release from one captured input. Supply an expected digest pointer
to pin those bytes before verification. It validates the archive's entries
directly, without extracting files. The result is suitable for offline
inspection and for an application's separate publisher decision.

`ImportDirectory` first snapshots the directory into private staging and validates
that snapshot. Editing the source afterward cannot change the installed release.
`ImportArchive` records the captured archive digest and matches any supplied
pin. Both return the Lease that holds the published release until the caller
closes it. A consumer-controlled HTTPS
fetcher may supply a private local file; this package does not select network sources.

`Open` requires an application Trust function, which receives the verified
`Release`. A matching digest proves consistency, not publisher trust. Applications check publisher, source, signatures if required,
and requested capabilities before publication. Rejection removes staging.
Each import checks publisher policy against its original source and canonical
release once. A cache hit verifies that same release and completes any interrupted
seal before issuing the lease. Its receipt and a subsequent `Acquire` or `Inspect`
describe the same immutable release.

Publishers can use `SignArchiveDigest` to sign the exact archive digest with
Ed25519. The application selects the trusted public key and verifies the
signature from its existing `Trust` callback with `VerifyArchiveSignature`.
`Lease.Install` checks that policy using the original import source, including
when the content was already cached. `Acquire` keeps content available to an
existing consumer and carries no publisher approval for a new installation.
Use Host retirement or scope fencing to withdraw existing execution authority
when publisher policy changes.

Only regular files are accepted. Symbolic links, special files, traversal, absolute
paths, platform-reserved names, duplicate destinations and case aliases are refused.
Portable paths use ASCII to avoid filesystem-dependent Unicode aliases. The
manifest declares whether an artifact is executable. Inputs with Unix execute
bits must match that declaration on Unix. Windows admits executability through
the manifest and projects the cache seal through read-only attributes. Setuid,
setgid and sticky bits are rejected.
`Limits.MaxEntries` counts files, directories and their implicit ancestors. Directory
imports and cache revalidation read bounded batches against that same inventory;
they refuse excess entries before allocating or sorting the rest of a directory. Source
and expanded bytes, manifest bytes and compression ratio have explicit configurable
bounds. ZIP checksums and artifact hashes are both verified.
Staging belongs to one installation operation and is removed unless atomically
published. Validated content is read-only in the content-addressed cache.
On Unix each file is synchronized after its final seal. Descendant directories are sealed
and synchronized from the leaves upward, then the root's entries are synchronized
before rename. Under admission, publication renames the root, seals and
synchronizes that same inode, and synchronizes the cache parent before issuing
its first lease. Sealing the root after rename supports macOS filesystems that
refuse renaming a non-writable directory. A parent sync alone does not make child
entries or permission changes durable. Windows flushes staged data before setting
read-only attributes and uses write-through rename for cache publication and
withdrawal. Readers refuse a release if its root or
any descendant has noncanonical permissions. Reimport of the same trusted release revalidates the original tree
and its trust projection before explicitly repairing the entire seal under
admission, even when the root was already read-only. Acquire and leased reads
never change filesystem permissions.
Collection changes only the root's mode after excluding every lease and retention
claim, restores that mode if withdrawal fails, and unseals descendants only after
the directory has left the public namespace.

`Acquire` holds a read lease under the Host's same Admission. `Read` returns verified
detached bytes, and `Executable` exposes only a verified declared executable while
its lease remains alive. The process runner makes its own verified executable
snapshot before spawn. Cache inspection repeats path, entry-capacity and file-mode
admission for the entire tree. Every leased read checks size, digest and
executability against bytes and permissions captured from the same physical file.
Read-only permissions are not treated as a cryptographic proof.

`Remove` enters the same admission gate and checks both active leases and the
application's current retention query. That query includes installation, durable
business and execution protections as appropriate. Storage errors or recovery
barriers cannot become permission to collect. Closing a lease releases only that
read; it does not disable an installation or delete application data.
Cancellation and recovery raised during the retention read are checked before
withdrawal; an invalidated query cannot remove the original immutable release.

Copies of a Lease share its original content claim. Closing any copy closes that
claim once, while independent acquisitions keep their own protection. A closed
Lease retains only its detached release declaration and cannot keep the Store alive.

Example build and validation commands are provided by the Frame author tools.
Independent consumers can call these public functions without importing Flame.
