# Managed local processes

`managed.Driver` implements the `local-process` profile using the independent
`frame-runner` and the [public stdio protocol](../process/WIRE.md). It receives an already
approved Frame `Setup`; it performs no global provider lookup. The optional
[MCP adapter](../mcp/README.md) can replace the wire protocol for a registered driver.
Every protocol selected by this managed local Driver uses the same durable
attempt, runner, and exit-proof path.

`process.Connect` binds the same Frame wire to an opener supplied by a channel adapter,
including [remote TLS](../remote/README.md). The opener authenticates or starts
its peer and transfers the channel on success. Frame claims the original Setup
before opening the channel, rechecks admission after the open and again after
hello, and registers the peer's local release with that Setup's Lifetime. Local
retirement closes the channel and joins its accepted handlers. Only the original
execution owner can prove program exit; the managed local Driver uses its
Runner and durable proof path for that conclusion.

When either stdio or an authenticated channel loses its peer, the conversation
cancels the original Host instance. The Host withdraws its exports and retires
that instance through the same resource graph.

Open a temporary supervisor with `managed.OpenLocal(stderr)`, connect to an
operator-owned endpoint with `managed.DialSupervisor(endpoint)`, or use
`managed.NewDaemon(executable, directory, startTimeout)` for the installed
runner. Pass it in `managed.Config.Supervisor` and close owned supervisors
after the Host releases its instances. A repeated close can join an interrupted
shutdown. `Observe` returns exit evidence from the original runner.

Pass the issued Host in `managed.Config.Host` and register the driver with
`host.RegisterDriver(driver)`. The driver uses that Host's durable authority for
`managed.AttemptStore` and accepts only its Setup handles. SQLite implements the storage contract. `Source` resolves
the approved executable, arguments and optional contribution metadata; the Host supplies exact published descriptors. Configuration hashes
exclude secret values; environment credentials are supplied only to the runner.
The caller explicitly supplies frame and retirement limits.

For the managed Go stdio profile on Windows, use the runner's [local named
pipe](../../../internal/runner/README.md) with a private NTFS state directory and an explicit
`SystemRoot` in the launch environment. Supply the approved Windows executable
and digest through the same `Source` contract. The runner's original process
handle and SQLite retain direct-child evidence through reopening.

Each creation is protected by a durable attempt before runner dispatch. The
actual process, handshake, setup and exports belong to the instance Lifetime.
Failed setup, stale publication and cancellation close that same resource. A
timeout or lost runner remains unconfirmed and retains its dependency closure.
The instance reserves its exit resource before recording the attempt. Refused
resource admission creates no durable history and needs no compensating release.
`RecordAttempt` reports its original transaction's conclusion. A definite refusal
retires that same local resource without durable settlement. A failed or
interrupted acknowledgement retains the original execution in the driver's live
set; its close settles the exact attempt with its non-dispatch proof. If settlement
is interrupted by a deadline or a disconnected runner, the driver keeps the
original handle and resumes the recorded handoff at the configured close
interval. An unavailable observer can stop waiting. An unknown or fenced
attempt remains unconfirmed. Explicit `Reconcile` can accept new evidence
without repeating approval, launch or completed protocol cleanup.
Before recording that attempt, the driver validates and freezes the original
launch request. Its exit evidence consists of bounded names, so every proof it
can produce is valid, storable SQLite evidence.
The persisted runner proof contains its immutable `ExitReceipt`; diagnostic
reason, PID and exit code remain on the runner's original observation. The same
receipt identity is acknowledged after durable acceptance, so diagnostic growth
cannot prevent an admitted process from handing off its actual exit.
Admitted creations queue in the driver, one at a time, because the runner
serializes creation where a queued request could no longer be withdrawn. A
creation cancelled while queued keeps the runner's non-dispatch proof; once
dispatched, the driver joins the original `Launch` instead of cancelling it, so
cancellation cannot discard its acknowledgement and leave an unknown creation.
A `Runner` given a done context must not dispatch.
A unique original `LaunchResult` can prove that its own request was never
written. The driver retains this exact result; a later nondispatched retry could
not disprove earlier acceptance. Runner capacity refusal is recorded by the
original authority as `NotCreated`, preserving the request and proof even when
all active slots are occupied. Both forms settle current-epoch protection without
manufacturing an exit from NotFound or a timeout.
`Reconcile` advances the original close and consumes late terminal evidence only
after the original protocol and attachment cleanup has completed. It refuses
earlier calls before changing the attempt or acknowledging its result. It never
repeats creation or protocol cleanup. Once SQLite accepts the exit proof,
reconciliation resumes the handoff from that receipt.

On Host restart, call `Recover` behind the recovery barrier before admitting any
new work. It fences older creation epochs and retires old attempts. An absent
attempt proves non-creation only when the original runner's `ProveAbsent`
observes both the durable fence and missing attempt in one locked operation.
The driver verifies that evidence against the original attempt before settling
its SQLite protection. Changing runners between control requests stays unknown;
a new runner cannot infer ownership from a PID or erase an old protection.

The runner's release proof covers its directly owned child. An application that
allows plugins to start additional processes must provide a stronger execution
profile with evidence for that larger resource set.

Managed retirement requests a Lifetime close on a live, negotiated stdio
connection, including after a failed preparation. Its reply supplies cleanup
diagnostics. The Runner's separate exit proof settles durable protection.

Go plugins call `process.ServeStdio` with a `process.Unit`. Setup receives exact imported
services and a structured Lifetime. Preparation, activation and accepted calls
belong to that Lifetime; retirement joins them before cleaning up their resources.
Preparation and activation acknowledge only after their callbacks complete with
uncancelled work and an open original Lifetime. Failed or interrupted callbacks
begin that Lifetime's retirement. Lifecycle phases track preparation progress;
the Lifetime alone owns closure, including closure requested by plugin code.
Serve captures the unit's capabilities before the handshake. Replacing an author
capability or a method lookup result cannot change the described instance's contract.
`frame.Service.Invoke` and `frame.StreamingService.Stream`
accept a `frame.Invocation`. Construct queries with `frame.NewQueryInvocation` and
commands with `frame.NewCommandInvocation`; the business caller supplies the original
command identity. Every relay carries that same value to the final handler.
The admitted method owns kind and schema validation. Queries cannot carry command
identity, and commands cannot execute without it. Transport request IDs remain
separate from business command identity and never authorize replay.

Typed method construction, local implementations, schema derivation and invocation
validation belong to [Frame contracts](../../../docs/architecture.md#contract-and-value-owners).
A process protocol consumes those admitted contracts through `Setup.Capability`;
it never reparses descriptors or chooses a different callable identity.
`frame.Service` and `frame.StreamingService` are shared by native and remote calls.

Local reply projection failures retain their original decode or shape cause
alongside `frame.ErrOutcomeUnknown`. Only incoming request failures become sanitized
wire refusals; an invalid reply cannot masquerade as a refusal before dispatch.
