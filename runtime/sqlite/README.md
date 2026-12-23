# SQLite settlement and execution protection

This optional adapter keeps a Host's durable authority in one local SQLite file.
It requires a reliable local filesystem.

- A persistent `.frame-lock` sidecar holds the single Store authority: Unix uses
  an exclusive file lock, Windows an unshared NTFS handle. A second Host on the
  same database fails to open. Keep the sidecar in place; database and lock
  paths must be regular files without hard links.
- The database runs with WAL, synchronous FULL, foreign keys and committed reads.
- `Open` returns a `Store` value handle that implements `framehost.Durable`. Pass
  it as `host.Config.Authority`; the Host derives its admission gate and epoch
  from it. Copies share one private authority and one shutdown.
- A failed `Open` or `OpenSchema` releases what it acquired and returns a zero
  handle. Zero handles refuse operations with `frame.ErrInvalid`; closing one is safe.

## Owner schemas

`Open` takes the complete set of `OwnerSchema` declarations. Each owner supplies
its business tables, optional seed statements and a trusted reference query that
reports the release digests an installation still needs.

- The write grant of an owner is derived from the relations its statements
  create; there is no separate allowlist. Seeds cannot touch Frame tables or
  another owner. Virtual tables are refused because their modules can write
  outside the declared relation.
- After `Open`, schema changes are closed. A SQLite authorizer on the physical
  connection limits every callback, including views, triggers and cascades, to
  the owner's admitted relations. Transaction control, attachments and
  configurable PRAGMAs are refused; metadata PRAGMAs are allowed.
- Reopening compares the installed catalog with a rehearsal of the same
  declarations and the stored write set of each owner. An unsupported schema is
  refused before any plugin setup runs.
- Register `owner.UseOwner()` with the same Admission before its first
  destructive dependency check; that check seals the owner set.
- `OwnerSchema.ProjectInstallation` writes the owner's projection inside the
  installation transaction, in owner identity order, under its normal grant.
  The change carries the transition caller's `Intent`.

## Business submission

1. `Owner.Prepare` allocates a monotonic `SubmissionID` and stores the original
   request. Preparation does not authorize plugin execution.
2. `Owner.Commit` enters `Admission.Admit`, starts `BEGIN IMMEDIATE`, checks the
   request and terminal state, and runs the trusted mutation with the admitted
   context and a scoped `Executor`. Validate the binding there with
   `Host.ValidateBindingUnder` or `Host.ValidatePlanUnder` and write the business
   record in the same transaction. Do not enter another admission or transaction
   from the callback; plugin effects run after Commit returns.
3. The mutation returns bounded evidence locating its change. The evidence,
   terminal conclusion and business record commit in the same transaction.

`Committed` and `NotCommitted` are terminal. Repeating an identity returns its
original conclusion and a changed request conflicts. Cancellation is checked
before COMMIT. A failed BEGIN or ROLLBACK discards its connection. An unresolved
commit raises RecoveryRequired instead of authorizing a retry, and a panic
settles the same way as an error.

`Owner.Update` admits a compare-and-set on an existing business row in its own
transaction. `Store.Read` and `Database.Read` lend a read-only `Reader`.

Every issued executor, reader and cursor expires with its callback. Nested
`Database.RunInTx` joins the outer transaction. The pool is never exposed.

`Settlement` reads the original conclusion. `RecoverPrepared` rejects remaining
Prepared intents once this Store holds exclusive authority. The composition root
calls `Admission.Recover` after restoring every owner and execution scope.
`Host.Restore(ctx, plugins)` projects the committed installation catalog under
maintenance.

Every transition validates the stored request digest. Reopening verifies all
retained evidence; corrupt or missing evidence fences admission. Until the next
reopening, dependency and recovery queries read only what is still open, so
settled history adds nothing to their cost.

`Close` seals new transactions, joins admitted ones, closes the pool and
releases the lock. A lost standalone commit acknowledgement fences that Database;
reconcile the business operation and open a new one.

## Evidence retention

`RetainEvidence` pins evidence for a recovery holder and `ReleaseEvidence`
removes the pin. `Compact` and `CompactSettled` delete the prefix of
settled, unreferenced submissions and advance the watermark in one
transaction; older queries return `ErrEvidenceExpired`, which never authorizes
reusing an identity. `OwnerSchema.ReclaimSettledOnCapacity` reclaims that prefix
when a full ledger reserves the next submission.

Installation changes commit the catalog and business projections in one
transaction. SQLite matches the original row when updating or removing it and
reports a stale binding on a mismatch. The Host projects the result before
releasing admission. At reopen with retained installations, restore the catalog
before clearing the recovery barrier. If a commit is indeterminate, restore the
catalog under maintenance before admitting another change.

## Execution protection

Drivers construct the Host vocabulary `host.Attempt`, `host.ExitProof`,
`host.AttemptState` and `host.AttemptRecord`; this Store persists and verifies it.

- `RecordAttempt` stores the exact unit, binding, profile, Realm and epoch before
  creation and returns the transaction's `CommitState`. A capacity refusal is
  `NotCommitted`. Repeats must match the original bytes.
- `SettleAttempt` ends the protection of exactly one request with its exit or
  non-dispatch proof. After an uncertain approval it also observes that the
  request was never recorded; it never creates an attempt.
- `AcceptExit` stores a proof while its owner still awaits an acknowledgement. The
  attempt stays pending until it is settled. An unknown attempt is refused.
- Each durable Use names its execution. A child inherits its parent's execution,
  Realm, epoch and scope grant, verified in the admission transaction.
  `ApproveUse` returns the commit state separately from diagnostics; `SettleUse`
  records the Host's `frame.ReleaseProof` after comparing the stored request.
- After reopening, `SettleRealmExit` settles what an earlier Host left in a Realm
  from the proof of its exit: one Use with everything delegated through it, or a
  whole execution.
- `Attempt`, `Use`, `PendingAttempts`, `UnsettledRealmProtection`,
  `ExecutionDependencies` and `ObserveProtection` read verified records in one
  committed view. A runner crash, lost connection or new epoch never proves exit.
- An attempt and a Use each exit once. The first proof stands, and a later one
  can only complete its handoff. Releases run under `Admission.Maintenance`.
  Corruption found while advancing protection raises the recovery barrier.

`Config.MaxRequestBytes` (default 1 MiB) bounds submissions, raw installation
configuration bytes and protection records. Exit proofs use their own
`MaxExitEvidenceBytes` limit so an admitted execution can record its release.

## Browser Realms

`RegisterRealm` stores the operation that opened a Realm and a verifier of its
resume token, never the token, and returns its `CommitState`. After an
indeterminate commit, `RealmOperation` resolves the credential by that operation
ID. `MarkRealmDestroyed` records that the trusted host witnessed the end of the
Realm's document, from which a later Host proves the exit of all its executions.

## Reopen, replace and back up

Reopen with the same owner schemas. Before replacing a deployment, stop new admissions, join runner and browser executions and settle
their proofs. A fresh directory is a new authority. Back up after closing the
authority, keeping the database, WAL and application state together. A restored
backup holds evidence, but surviving executions are still confirmed by their
original runner or Realm.
