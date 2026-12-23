# Managed local processes

`managed.Driver` implements the `local-process` profile with the independent
`frame-runner` and the [public stdio protocol](../../sdk/go/process/WIRE.md). It receives an
approved Frame `Setup` and performs no provider lookup. The
[MCP adapter](../mcp/README.md) can replace the wire protocol; every protocol
uses the same durable attempt, runner and exit-proof path.
Omit `Config.Protocol` to use stdio. A typed nil protocol is invalid. If
preparation returns no connection, the driver releases the program content
without recording an attempt or launching the program.

`transport.Connect` binds the same wire to an opener supplied by a channel adapter,
such as [remote TLS](../remote/README.md). Frame claims the Setup before opening,
rechecks admission after the open and after hello, and ties the peer's release to
the Setup's Lifetime. Losing either kind of peer cancels the Host instance, which
withdraws its exports and retires. Only the execution owner proves program exit.

## Composition

Open a temporary supervisor with `managed.OpenLocal(stderr)`, dial an operator's
endpoint with `managed.DialSupervisor(endpoint)` or use
`managed.NewDaemon(executable, directory, startTimeout)` for the installed
runner. Pass it as `managed.Config.Supervisor` and close owned supervisors after
the Host releases its instances. Cancellation stops waiting for shutdown. A
repeated close joins an in-flight shutdown or retries a failed release. The
local runner also removes its temporary journal during shutdown. `Observe`
returns the runner's exit evidence.

Pass the issued Host as `managed.Config.Host` and register the driver with
`host.RegisterDriver(driver)`; it uses that Host's durable authority as its
`managed.AttemptStore` (SQLite implements it) and accepts only its Setups.
`Source` resolves the approved executable, arguments and optional contribution
metadata. Configuration hashes exclude secret values, which reach only the
runner. Frame and retirement limits are explicit. On Windows use the runner's
[named pipe](../../internal/runner/README.md) with a private NTFS directory
and `SystemRoot` in the launch environment.

## Attempts

The instance reserves its exit resource, then the driver validates and freezes
the launch request and records a durable attempt before dispatch. Refused
resource admission leaves no history. The process, handshake, setup and exports
belong to the instance Lifetime; failure, stale publication and cancellation
close it, while a timeout or lost runner stays unconfirmed and keeps its
dependency closure.

- `RecordAttempt` reports its transaction's conclusion. A definite refusal
  retires the local resource without settlement; an interrupted acknowledgement
  keeps the execution live and its close settles the attempt with the
  non-dispatch proof.
- Creations run one at a time because the runner serializes them. A creation
  cancelled while queued keeps its non-dispatch proof; once dispatched, the
  driver joins `Launch` instead of cancelling it. A `Runner` given a done context
  must not dispatch.
- A `LaunchResult` can prove its own request was never written, and capacity
  refusal is recorded as `NotCreated`. Both settle protection without inventing
  an exit from NotFound or a timeout.
- The persisted proof carries the runner's immutable `ExitReceipt` with bounded
  names; diagnostics stay on the observation. The driver stores the proof,
  acknowledges its receipt to the runner and then settles the attempt.
- Interrupted settlement keeps the handle and continues at the close interval
  from the step that failed. `Reconcile` consumes late evidence only after
  protocol and attachment cleanup finished, never repeating creation or cleanup.

On restart, call `Recover` behind the recovery barrier before new work. It fences
older epochs and retires old attempts. Absence proves non-creation only through
the original runner's `ProveAbsent`; a new runner cannot infer ownership from a
PID. The runner's proof covers only its direct child, so plugins that start more
processes need a stronger execution profile.

Managed retirement asks a negotiated connection to close its Lifetime, even
after failed preparation; the reply carries cleanup diagnostics and the Runner's
exit proof settles protection.

## Go plugins

Go plugins call `process.ServeStdio` with a `process.Unit`. Setup receives exact
imported services and a structured Lifetime that owns preparation, activation
and accepted calls. Callbacks acknowledge only with uncancelled work and an open
Lifetime; failure begins retirement. Serve captures the unit's capabilities
before the handshake.

`frame.Service.Invoke` and `frame.Service.Stream` take a
`frame.Invocation` from `frame.NewQueryInvocation` or
`frame.NewCommandInvocation`; relays carry the caller's command identity to the
final handler, and transport request IDs never authorize replay. Protocols
consume admitted contracts through `Setup.Capability` without reparsing
descriptors ([contracts](../../docs/architecture.md#contract-and-value-owners)).
Reply projection failures keep their cause alongside `frame.ErrOutcomeUnknown`;
only incoming request failures become sanitized refusals.
