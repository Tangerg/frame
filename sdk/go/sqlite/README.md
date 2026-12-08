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
  from it. Copies share one private authority and one shutdown, so reassigning a
  caller's variable never redirects an issued Owner or reservation.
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

Start a fresh state directory for this format. Development data is regenerated
from current owner declarations.

## Business submission

1. `Owner.Prepare` allocates a monotonic `SubmissionID` and stores the original
   request. Preparation does not authorize plugin execution.
2. `Owner.Commit` enters `Admission.Admit`, starts `BEGIN IMMEDIATE`, checks the
   request and terminal state, and runs the trusted mutation with the admitted
   context and a scoped `Executor`. Validate the binding there with
   `Host.ValidateBindingUnder` or `Host.ValidatePlanUnder` and write the business
   record in the same transaction. Do not enter another admission or transaction
   from the callback; plugin effects run after Commit returns.
3. The mutation returns bounded evidence locating its change. An optional
   synchronization callback runs after a confirmed commit and before admission
   reopens; its failure keeps the commit and raises the recovery barrier.

`Committed` and `NotCommitted` are terminal. Repeating an identity returns its
original conclusion and a changed request conflicts. Cancellation is checked
before COMMIT. A failed BEGIN or ROLLBACK discards its connection. An unresolved
commit raises RecoveryRequired instead of authorizing a retry, and a panic
settles the same way as an error.

`Owner.Update` admits a compare-and-set on an existing business row in its own
transaction. `Store.Read` and `Database.Read` lend a read-only `Reader`.

Every issued executor, reader and cursor expires with its callback; the scope
joins its cursors before restoring connection authority. Nested readers share
read leases and the writer regains authority only after the last one returns.
Nested `Database.RunInTx` joins the outer transaction. The pool is never exposed.

`Settlement` reads a conclusion; `Pending` lists records that need restoration or
synchronization; `Confirm` records synchronization. The composition root calls
`Admission.Recover` after restoring every owner and execution scope; recovery
never replays mutations. `RecoverPrepared` settles remaining Prepared intents
once this Store holds exclusive authority. `Host.Restore(ctx, plugins)` reads and
projects the committed installation catalog under maintenance.

Submission state is closed: prepared, committed or rejected awaiting
synchronization, and committed or rejected synchronized. Every transition
validates the stored request digest. During preparation SQLite's retained row
count and indexed integer endpoints must agree with the issuance and compaction
watermarks. Reopening verifies the count and original evidence from the rows.
Corrupt or missing evidence fences admission.

`Close` seals new transactions, joins admitted ones, closes the pool and
releases the lock. A lost standalone commit acknowledgement fences that Database;
reconcile the business operation and open a new one.

## Evidence retention

`RetainEvidence` pins evidence for a recovery holder and `ReleaseEvidence`
removes the pin. `Compact` and `CompactSettled` delete the prefix of
synchronized, unreferenced submissions and advance the watermark in one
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
- After an uncertain acknowledgement, `SettleAttempt` either settles that exact
  request with its exit or non-dispatch proof or observes its absence; it never
  creates an attempt. `ReleaseAttempt` and `AcceptExit` require an existing record.
- Each durable Use names its execution. A child inherits its parent's execution,
  Realm, epoch and scope grant, verified in the admission transaction.
  `ApproveUse` returns the commit state separately from diagnostics; `SettleUse`
  records the Host's `frame.ReleaseProof` after comparing the stored request.
  After reopening, `ReleaseRealmUse` requires the Realm's exit proof.
- `Attempt`, `Use`, `PendingAttempts`, `ExecutionUses`, `ExecutionDependencies`
  and `ObserveProtection` read verified records in one committed view. A runner
  crash, lost connection or new epoch never proves exit.
- Replaying the same proof is idempotent and a different proof conflicts.
  Releases run under `Admission.Maintenance`. Corruption found while advancing
  protection raises the recovery barrier.

`Config.MaxRequestBytes` (default 1 MiB) bounds submissions, raw installation
configuration bytes and protection records. Exit proofs use their own
`MaxExitEvidenceBytes` limit so an admitted execution can record its release.

## Browser history capacity

`Config.MaxRealmHistoryBytes` (default 256 MiB) bounds retained Realm credential
fields, receipt identities and digests, completed receipts and the reserved reply
envelope of unfinished operations. Each row's charge is derived from the row.
SQLite maintains their total in the same transaction as each row change and
verifies the total when reopening the store.

`RegisterRealm` returns its `CommitState`; after an indeterminate commit,
`RealmOperation` resolves the credential by its opening operation ID.
`ReserveRealmReceipt` fixes the request digest before the operation starts and
returns a `ReceiptReservation` that the caller must settle with `Record`;
`sql.ErrNoRows` proves the reservation rolled back. Exhaustion returns
`frame.ErrCapacity`; replay of an admitted operation needs no new capacity.

A new epoch discards its predecessor's live control replies but keeps Realm
verifiers for original cleanup. Nothing evicts history to invent exit proof;
reopen with a larger budget when retained responsibility fills it.

## Reopen, replace and back up

Reopen with the same owner schemas and installation catalog layout. A legacy
installation catalog requires a fresh data directory. Before replacing a
deployment, stop new admissions, join runner and browser executions and settle
their proofs and receipts. A fresh directory is a new authority. Back up after closing the
authority, keeping the database, WAL and application state together. A restored
backup holds evidence, but surviving executions are still confirmed by their
original runner or Realm.
