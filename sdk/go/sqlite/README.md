# SQLite settlement and execution protection

This optional adapter uses one local SQLite file and the Host's existing
`framehost.Admission`. A held operating-system lock on a persistent `.frame-lock`
sidecar grants one Store authority; opening another Host on the same database
fails. The sidecar stays in place after release and must not be replaced while a
Store is alive. Database and lock paths must be regular files without hard links.
The sidecar keeps authority distinct from SQLite's own locks. Unix uses an
exclusive file lock. Windows opens the original NTFS sidecar without write or
delete sharing. The database uses WAL, synchronous FULL, foreign keys and
committed reads. The profile requires a reliable local filesystem.

The Realm record stores a trusted document host's terminal destruction
observation under the original ID and epoch. An authority reopening this schema
can finish releasing the exact browser obligations covered by that observation.

`Open` accepts the complete current set of `OwnerSchema` declarations. Reopening
compares the installed SQLite catalog with a rehearsal of those declarations
and verifies the stored table and view write set of each owner. The catalog
comparison ignores comments and layout at structural SQL boundaries while
preserving quoted values, adjacent SQL bytes, and virtual table arguments.
Initialization statements supply new stores with starting facts. An existing
store keeps its committed business data.

The current format stores write sets in `frame_owners`. Start a fresh data
directory with this format and keep earlier directories with their original build.

Each owner supplies its original business tables and a trusted reference query that
answers with the release digests the queried installation still needs; the Host
owns the installation side of each dependency and its canonical order.
Register the resulting `Owner` with the same
Admission through `RegisterUseOwner` before its first destructive dependency check.
That check seals the owner set for the life of this Admission. Frame does not create a competing business
reference-count ledger. Every admission read uses a new current transaction.
`Store.Owner` returns an `Owner` value capability. Store that value and register it
directly: reassigning a local variable cannot replace the Store's declaration or
the reference reader already captured by Admission. A zero Owner refuses all
operations with `frame.ErrInvalid`; its diagnostic `ID` is empty.

`Open` returns a `Store` value handle. Hosts and drivers retain that value, so
reassigning the caller's variable cannot redirect their original database. Copies
compare by their one private authority. Issued Owners and receipt reservations
retain that authority directly. Copying or replacing a caller's Store handle
cannot redirect an accepted capability to another database, admission gate or
epoch. Every retained copy joins the same physical database shutdown.
A Store is a `framehost.Durable` authority. Pass it as `host.Config.Authority`:
the Host derives its admission gate and creation epoch from the Store, persists
installations and protects surviving executions through that one value.
Standalone transactions capture their original database owner before application
callbacks. A lost commit acknowledgement fences and closes that owner even when
the callback replaces its public Database handle.

Schema admission derives each owner's write grant from the relations its original
statements create. There is no separately maintained table allowlist. An owner
may seed those relations, but cannot modify Frame's tables or another owner's
schema during initialization. Once Open returns, schema changes are closed;
business callbacks can only change rows in their admitted relations. Views,
triggers and foreign-key cascades remain subject to the same physical connection
authorizer. A view or trigger cannot delegate another owner's write authority.
SQLite's own catalog and sequence tables never become business write grants.
Schema declarations cannot create virtual tables: their modules can expose
physical database pages or other writes outside the declared relation, which
this grant cannot assign to a business owner.

`OwnerSchema.ProjectInstallation` writes that owner's installation projection in
the original installation transaction, under the same schema grant as its other
mutations. Frame alone changes installation state and settles the private
submission. Projection callbacks run in owner identity order; each grant expires
and joins its cursors before the next owner receives the connection.

## Reopen and replace a state directory

Reopen the original authority with the same admitted owner schema. Before
replacing a deployment, stop new business admissions, join the original runner
and browser executions, and settle their original proofs and business receipts.
A fresh directory starts a new authority. Export any business data you intend
to carry over after those owners have settled their work.

Take a backup only after closing the authority and stopping writers. Keep the
SQLite database, any remaining WAL and the application's state together. A
backup restores recorded evidence. The original runner or Realm still owns
confirmation for execution that may survive restoration. Recovery uses the
original operation and command identity to inspect its receipt.

An unsupported schema is refused during `Open`, before a Host can run plugin
setup. Applications that change the schema provide their own offline data
export and import policy with one writable authority at a time.

### Migrate execution protection

Close the previous Host and take a consistent SQLite backup. Apply the
corresponding conversion for each table that still has a `state` column.

```sh
sqlite3 -bail /path/to/backup.db < sdk/go/sqlite/migrations/use-release-proof.sql
sqlite3 -bail /path/to/backup.db < sdk/go/sqlite/migrations/attempt-acknowledgement.sql
```

Both transactions check the old state against its evidence before removing
it and its index. An attempt with a proof can still await Runner acknowledgement.
Only a fully released attempt receives the acknowledgement bit. The
original approval, proof bytes, outstanding Uses, and application tables stay
in place. Reopen the converted copy with the same owner configuration. The
Host validates every stored approval and proof before advancing the epoch.
Make that verified copy the sole writable authority when resuming the application.

Execution requests now store one `source` and its exact `units`. For a database
with the former `binding` field, run this conversion on a **closed backup** from
the repository root before reopening it:

```sh
GOWORK=off go run ./cmd/attemptroot /path/to/backup.db
```

The transaction verifies the stored request digests, checks that every old root
belongs to the original source, and validates reachability from that source.
It rewrites only the request and its digest. A disagreement rolls back the
whole conversion. Exit proofs, acknowledgements and business rows retain their
original bytes. A repeated conversion of the same copy is safe.

## Business submission

`Owner.Prepare` allocates a monotonic `SubmissionID` and writes its original request
in one transaction. The identity becomes usable only after that transaction has
settled. Preparation does not authorize plugin execution.

`Owner.Commit` enters `Admission.Admit`, starts `BEGIN IMMEDIATE`, checks the original
request and terminal state, and invokes a trusted application mutation with that
admitted context and transaction. Validate the prepared binding through
`Host.ValidateBindingUnder` or `Host.ValidatePlanUnder` inside this callback, and
write the original business record in this same transaction. Use the supplied
context and Executor for all SQL. Do not call another admission or transaction
entry from the callback. Plugin effects and network calls run after Commit returns.

For a later transition identified by the original business row, `Owner.Update`
admits the row's compare-and-set in its own transaction. When its commit cannot
be proved, recovery reads the original row before any new admission.
`Store.Read` exposes only a scoped `Reader`; a SQLite authorizer on the original
physical connection rejects writes, including DML expressed through query APIs.
Owner callbacks receive a scoped `Executor`, and every issued capability and
cursor expires when its callback ends. `QueryRowContext` returns `*Row`, which
projects a cursor held by that same scope. The scope closes and joins all its
cursors before restoring connection authority; canceling a query alone cannot
prove that a later `Rows.Next` or `Row.Scan` has stopped.
Each physical cursor retains its first driver `Close` result, including closure
initiated by the caller, EOF or cancellation. Transaction settlement reads that
original evidence after joining the cursor. A later `database/sql.Rows.Close`
returning nil cannot erase a cleanup failure. SQLite's finalizer may repeat the
last statement-evaluation error after destroying the statement; that original
evaluation error remains distinguishable from an additional cleanup failure.
The Store never exposes its pool, so pool closure, independent writers and
connection settings remain with its original lifecycle owner. Application adapters
compose by passing the issued capability explicitly. The standalone transaction
methods belong to the `Database` handle returned by `OpenSchema`, never a raw
`*sql.DB`. `Database.Executor` grants an executor only inside the original
transaction context. For independent reads, `Database.Read` lends a scoped `Reader`; direct
pool queries, settings and closure are not exposed. Store and standalone
transactions compose the same transaction and physical-connection owner.
`OpenSchema` uses modernc's registered
connector and preserves its registered functions, collations and connection hooks.
Both read and write callbacks reject transaction control, attachments and
configurable PRAGMAs. Metadata-only PRAGMAs may inspect databases, tables, columns,
indexes, foreign keys and the SQLite runtime. Changing or removing an authorizer
expires prepared statements, so a previously compiled statement cannot bypass a
later read scope. Standalone nested readers receive their own expiring capability;
the original writer regains its authority only after the final reader returns.
Nested `Database.RunInTx` joins the original transaction and reports its callback's error
and cancellation cause together. This completion rule is the same as an independent
transaction; returning that error to the outer owner prevents COMMIT. A caller
that catches an ordinary nested error still owns its decision to continue the
outer transaction.

The mutation returns bounded evidence locating its committed change. This is
submission evidence, not a plugin's business receipt. Actual business results stay
with their original owner. An optional synchronization callback updates the local
authority after a confirmed commit and before admission reopens. Its failure
preserves the committed conclusion and raises the recovery barrier.
These obligations also survive a panic: an entered mutation settles its original
rolled-back intent before admission returns, and an interrupted post-commit
synchronization keeps admission fenced until the owner restores it.

`framehost.Committed` and `framehost.NotCommitted` are terminal. Repeating the same identity returns its
original conclusion; changing its request is a conflict. Context cancellation is
checked before COMMIT. A failed BEGIN cannot prove whether a transaction exists,
so its connection is discarded rather than returned to the pool; the caller's
cancellation cause is preserved either way. A failed ROLLBACK also discards its
connection. Rollback or disposal is joined before the owner releases admission.
An unresolved commit or storage error raises RecoveryRequired instead of
authorizing a retry.

The statement policy is a SQLite authorizer on the transaction's connection.
The transaction removes it before COMMIT or rollback, including when its
callback panics; a propagated panic keeps its original cause.

The store relies on modernc's release semantics: `sqlite3_close_v2`,
`sqlite3_set_authorizer` and statement finalization release their resource
whenever they return. A finalize error repeats the statement's last evaluation
error, which `Rows.Err` already reports, so cursor and connection releases are
not tracked as separate unconfirmed outcomes.

Overlapping `RunReadSnapshot` callbacks share read leases on their original
connection, including scopes entered with an already read-only context. Only the
last lease restores the transaction policy; a sibling or nested reader cannot regain
write access because another reader returned first. Callbacks run without holding
the lease mutex, so nested scopes do not deadlock. Once the transaction callback
returns, its owner refuses new read leases and joins those already admitted before
COMMIT or rollback. Accepted callbacks must finish their own work; cancellation
does not let transaction settlement bypass them.

`Close` seals new Store or standalone Database transactions, joins those already
admitted, then closes the pool and releases the authority lock. Repeated `Close`
calls return the result of that one shutdown. Standalone commit acknowledgement
loss fences admission before the original connection is released. Transactions
already queued for that connection refuse their callbacks. The application must
reconcile the original business operation and open a new Database.

A failed `Open` or `OpenSchema` releases what it acquired and returns a zero
Store or Database; closing either is safe. An indeterminate business commit
reports `Indeterminate`, without speculative committed evidence.

`Settlement` reads the original conclusion. `RecoverPrepared` may settle remaining
Prepared intents only after this Store has acquired exclusive authority and old
connections have ended. Storage uses a closed submission state: prepared,
committed or rejected awaiting synchronization, and committed or rejected with
synchronization confirmed. `Settlement.Synchronized` is derived from that state;
there is no independently writable synchronization flag. Only committed states
may carry business evidence. Every settlement, pending read, confirmation,
recovery and compaction validates the original request digest and state evidence
before advancing it. Corrupt records fence admission instead of being repaired
into an actionable intent. Issuance and compaction watermarks define the exact
retained interval. New issuance, full reads and reopening require every sequence
in that interval; reading, confirming or retaining an issued identity whose
original evidence is missing also fences admission. An unknown identity or one
below the compaction watermark remains an ordinary caller error.
`Pending` exposes records requiring restoration or local
synchronization. `Confirm` records synchronization but does not clear the Host's
recovery barrier. The composition root calls `Admission.Recover` after restoring
all necessary owners and execution scopes; recovery does not replay mutations.
`Host.Restore(ctx, plugins)` reads committed installations from this same Store
under Host maintenance and then confirms that projection, so no caller sequences
the confirmation. `RecoverInstallations` may supply records for resolving
release definitions; passing a record copy back into Host is not a recovery
operation.

## Evidence retention

Protection writes have no submission journal. Their original transaction fences
admission when COMMIT is unknown; corrupt stored evidence also requires
recovery. A confirmed rollback after cancellation
or a statement failure leaves the Store writable for the business owner's
terminal receipt. An error category alone cannot establish commit uncertainty.

`RetainEvidence` pins detailed evidence for an explicit recovery holder.
`ReleaseEvidence` removes that holder monotonically. `Compact` and `CompactSettled`
share the same eligible prefix of synchronized, unreferenced submissions. The
write transaction determines that prefix, deletes the evidence and advances the
watermark together. Old queries return `ErrEvidenceExpired`. Expiration never
authorizes recreating an old identity.

Installation control receipts have no external recovery holder. The installation
call owns its private intent from preparation onward and concludes it on every
exit, including cancellation before mutation and panic. A
rejected intent releases capacity only after its original submission has settled
and synchronized; an unresolved or committed receipt remains available for its
original recovery and confirmation. This cleanup never infers rejection for a
public submission whose original request the caller has not proved.

## Execution protection

The execution request and its release evidence are Host vocabulary:
`host.Attempt`, `host.ExitProof`, `host.AttemptState` and `host.AttemptRecord`.
Drivers construct them; this store only persists and verifies them.

`RecordAttempt` persists the exact Unit, BindingSnapshot, profile, Realm and Host
epoch before first creation. A short-lived child uses its own attempt and exact
binding; it cannot silently enlarge an earlier approval. Repeated recording must
match the original identity and bytes.
It returns `(host.CommitState, error)` from the original transaction. A capacity
refusal reports `NotCommitted` and creates no execution-protection obligation.
The execution driver reserves its original exit owner before this call begins.
For an uncertain acknowledgement, `SettleAttempt` accepts that original complete
Attempt and verified exit or non-dispatch proof after the write has ended. Its
writer transaction either settles the same request or conclusively observes
absence. A different request or proof conflicts; settlement never creates an
absent attempt. `ReleaseAttempt` and `AcceptExit` still require an existing
record and preserve the original proof and outstanding runner acknowledgement.

The encoded request remains the original approval; the SQL identity is only its
lookup projection. Replay, delegated admission, reconstruction and settlement all
verify the same request digest, matching identity and complete domain invariants.
An approved row cannot carry the final exit proof, and a settled record must carry
complete proof for its original execution and Realm. Corruption discovered while
advancing protection raises the Host's recovery barrier before the transaction can
change its conclusion. Attempt epochs live only in their original request.

`Attempt` and `Use` look up an immutable operation by ID. `PendingAttempts`
returns approved attempts and outstanding exit acknowledgements.
`ExecutionUses` reads one execution's approvals. `ExecutionDependencies` reads
both tables in the same transaction and verifies every original request and proof
before excluding terminal records. Pending-attempt queries use that same complete
record admission. Reopening validates all protection records before advancing the
epoch or discarding old control replies; a terminal label without matching proof
cannot bypass recovery or release dependencies.
`ObserveProtection` reads attempts, Use approvals and the identities of recorded
scope proofs in the same committed view. An execution proof may already be
recorded while its attempt or Use settlements are still pending.
`Attempts` and `ExecutionDependencies` remain separate from business `Held`
queries. An idle Ready process may be retired by Host policy; its bytes and setup
dependencies remain protected until actual exit is proved. A runner crash, lost
connection or new Host epoch does not prove exit.

The trusted driver verifies the execution owner's evidence before calling
`AcceptExit(ctx, proof)` or `ReleaseAttempt(ctx, proof)`. Recovery settles a
delegated Use with `ReleaseRealmUse(ctx, useID, proof)`. The Store checks the
execution and Realm against the original approval. Replaying the same proof is
idempotent. A different proof conflicts. `AttemptRecord.State()` derives the
lifecycle state from that proof and the runner acknowledgement. These
settlements run under `Admission.Maintenance`. Recovery has its own gate.
Native in-memory Hosts can run independently of this package.

Host Use settlement persists the original `frame.ReleaseProof`, projected by its
confirmed `Close`. Cleanup diagnostics remain on that Lifetime; they cannot grow
the durable release record or originate another release transition. `ApproveUse`
returns the original transaction's `CommitState` separately from its diagnostic.
Validation, capacity refusal and an acknowledged rollback return `NotCommitted`;
the Host need not settle an approval that this call could not create. A successful
COMMIT remains `Committed` even when later cleanup reports an error. A failed
COMMIT with no acknowledged rollback remains `CommitIndeterminate`.
Storage-integrity and connection-release failures still fence the Store; they
are distinct from whether this approval committed. Submission owners reconcile
their own durable journals instead of treating a physical transaction's unknown
outcome as the business operation's final conclusion.

`SettleUse` runs for committed or unresolved approvals after the original
approval callback has ended, including when its commit acknowledgement was lost.
It accepts the entire original approval in the Store's current epoch. Its write
transaction compares the stored request bytes before recording the Host's
release proof. An absent row is conclusive behind the same writer barrier.
After reopening the Store, `ReleaseRealmUse` requires the earlier execution's
Realm exit proof.

`Config.MaxRequestBytes` defaults to 1 MiB and bounds business submissions and
the protection records a driver asks the Store to accept. Exit proofs are not
part of that budget: every proof field is a bounded name except its opaque
evidence, which `MaxExitEvidenceBytes` bounds. A valid proof is therefore always
storable, so admitting an execution never depends on probing whether its
eventual release would fit. A driver whose evidence can grow with its request
compares that evidence with `MaxExitEvidenceBytes` before admission.

## Browser history capacity

`Config.MaxRealmHistoryBytes` defaults to 256 MiB and must be positive when set.
It bounds the UTF-8 bytes of retained Realm credential fields and receipt
identities and request digests, plus completed receipt bytes or the full reserved reply envelope of
each unfinished control operation. SQLite derives each row's charge from that
row; no independently mutable memory counter or quota ledger decides admission.
This is a retained-payload budget, not a limit on SQLite pages, WAL files,
application tables or execution-protection evidence.

`RegisterRealm` returns the transaction's `host.CommitState` alongside its
error. After an indeterminate commit, `RealmOperation` resolves the original
immutable credential by its opening operation ID. A Bridge with a reserved
Realm slot retains it until that original opening is confirmed or refused.

`ReserveRealmReceipt` fixes the original request digest and returns a
`ReceiptReservation` before a caller starts the operation. Reusing an identity
for a different request conflicts even before the first reply exists.
If the transaction body accepted the request but its commit was not acknowledged,
the original reservation accompanies the error. The caller must retain and settle
that handle; `Record` returning `sql.ErrNoRows` proves that the reservation rolled
back. An unavailable settlement leaves the original identity unresolved.
`Record` settles only that reservation and cannot replace a
completed result. A completed reply releases unused envelope bytes in the same
transaction. Exhaustion returns `frame.ErrCapacity`; replay and completion of an
already admitted operation do not need new capacity.

Opening a new authority epoch discards its predecessor's live control replies.
Realm verifiers remain charged because old execution owners still need their
original cleanup authentication. No timer or capacity eviction invents proof of
exit. Configure enough retained history for the deployment, or reopen with a
larger budget when that retained responsibility fills it.
