# Managed processes

Package `managed` runs a unit as a child process. A runner starts the process and
proves its exit, so the proof survives a restart of the Host. The process speaks
the [Frame protocol](../../sdk/go/process/WIRE.md) on its standard streams. Another
`transport.Protocol`, such as [MCP](../mcp/README.md), can take its place.

## Set up

1. Choose the runner:

   | Supervisor | Runner |
   | --- | --- |
   | `OpenLocal` | Part of this process. Its journal is temporary, so nothing can be recovered after a crash. |
   | `NewDaemon` | The installed [`frame-runner`](../../cmd/frame-runner/README.md), started when it is first needed. |
   | `DialSupervisor` | A runner that something else starts and stops. |

2. Create the driver with `managed.New` and pass it to `Host.RegisterDriver`. The
   Host needs a durable authority that stores attempts, such as
   [SQLite](../sqlite/README.md).
3. After a restart, call `Driver.Recover` before you end the recovery of the Host.
4. Close the supervisor after the Host has released its instances. A close that
   failed can be repeated.

`Config.Source` returns the `Program` of an approved unit. Put secrets only in
`Env`: other local users can read the arguments of a process. Its standard error
is discarded, unless `OpenLocal` was given a file for it.

Write a plugin with `process.ServeStdio` in Go or with
[`@frame/sdk/node`](../../sdk/typescript/src/node/README.md).

## Exit

The Host keeps an instance and its providers until the runner has proven the exit
of its process. A timeout, a lost runner or a missing process proves nothing. The
instance then stays `closeFailed`. When the runner answers again, `Reconcile`
settles it.

Processes start one at a time. A preparation that is cancelled while it waits
starts nothing. A start that is already in progress is never cancelled or
repeated: the driver waits for its result.

`Supervisor.Observe` reports the state of one attempt.
