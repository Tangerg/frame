# SQLite store

Package `sqlite` keeps a Host's installations and execution protection in one
file. Applications keep their own tables in the same file, so a business record
commits together with the binding that it uses.

Pass the Store as `host.Config.Authority`. `Open` locks `<path>.frame-lock`, so a
second Store on the same file fails to open. Keep the lock file and do not make
hard links to either file. Both need a local filesystem. The database uses WAL
with `synchronous=FULL` and enforces foreign keys.

## Application tables

Pass one `OwnerSchema` for each part of the application that stores rows:

- `Statements` creates its tables, indexes, views, triggers and first rows.
- `References` reads which releases of an installation the rows still need.
- `ProjectInstallation` writes rows in the transaction of an installation
  change. The change carries the caller's `Intent`.

An owner can read every table but write only what its own statements created.
Its callbacks cannot control transactions, attach databases or change settings.
Virtual tables are refused, because their modules can write to other tables.

Add `owner.UseOwner()` to `host.Config.UseOwners`. Without it the Host does not
know that a business record needs a release.

`Open` refuses a stored database that does not match the declared schemas. It
never migrates one.

## Submissions

A submission applies one business change at most once, even when a reply is lost.

1. `Prepare` stores the request and returns its `SubmissionID`.
2. `Commit` runs the mutation in one admission and one transaction. Check the
   binding there with `Host.ValidatePlanUnder` or `Host.ValidateBindingUnder`,
   write the business row and return evidence that locates it. Do not start
   another admission or transaction.
3. Start plugin work only after `Commit` has returned.

Another `Commit` of the same submission returns the stored settlement. With a
different request it returns `ErrConflict`. `Committed` and `NotCommitted` are
final: after a mutation that failed or panicked, prepare a new submission. If the
result of a commit is unknown, the admission requires recovery.

`Settlement` reads a result again. `Update` changes rows without a submission.
Executors, readers, rows and cursors end with the callback that received them.

An owner can keep 4096 submissions by default. `CompactSettled` drops the oldest
settled ones, and `ReclaimSettledOnCapacity` does so when the limit is reached.
`RetainEvidence` keeps one of them until `ReleaseEvidence`. A dropped submission
returns `ErrEvidenceExpired`, and its identity is never used again.

`OpenSchema` opens a database without a Host. After a commit with an unknown
result it refuses further work. Check the business row and open it again.

## Execution protection

A driver stores an attempt before it starts anything that can outlive the Host:

- `RecordAttempt` comes before the start. Unless it returns `NotCommitted`, the
  attempt must be settled later, even after an error.
- `AcceptExit` stores the proof of an exit before the runner forgets it.
- `SettleAttempt` ends the protection.

`host.AttemptProtection` makes the first and the last call for one attempt. The
first proof of an exit stands. A crashed runner, a lost connection or a new epoch
proves nothing.

`Config.MaxRequestBytes` limits a submission, an installation's configuration and
a protection record to 1 MiB by default. A proof has its own limit,
`host.MaxExitEvidenceBytes`, so an admitted execution can always record its exit.

## Reopen, replace and back up

A reopened Store with installations requires recovery:

1. Open it with the same owner schemas.
2. Create the Host and call `Host.Restore` with every release that the stored
   installations name.
3. Restore the other owners: `Owner.RecoverPrepared` for submissions, and
   `Recover` or its equivalent for each driver.
4. End the recovery with `Admission.Recover`.

Before you replace a deployment, stop new admissions, wait for runner and browser
executions and settle their proofs. A new file knows nothing about executions
that an earlier one protects.

Close the Store before you back it up. Keep the database, its WAL and the files
of the application together. After a restore, only the original runner or Realm
can prove the exit of an execution that is still running.
