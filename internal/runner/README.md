# Local process runner

The runner owns actual direct child processes and their `os.Process.Wait`
identity. It does not select providers, manage installations or decide business
results. The Host records an exact durable attempt before calling Launch.

## Running it

Build `./cmd/frame-runner` and start it with an absolute private `--directory`
and a `--socket` inside it. The runner pins that directory for every journal,
receipt and snapshot operation, so renaming it cannot redirect writes; a changed
pathname fences new creation. Do not move live state directories.

- Unix locks the directory inode and creates the socket with mode 0600. The full
  socket path must fit the platform's Unix address limit.
- Windows locks a file inside the directory, uses a named pipe admitted to the
  current user and authenticates the pipe owner before dispatch. Keep the NTFS
  directory under a trusted local parent. Requests must supply `SystemRoot`.
- State and socket paths need trusted owners. Root-owned sticky temporary
  directories may contain the runner directory.

`Server.Listen` publishes the socket under the directory lock and `Serve` accepts
only that listener. Shutdown joins the listener and connections before releasing
the lock. Once requested, shutdown continues independently of the caller's wait.
An in-process runner also releases its own temporary journal. Daemon `Close`
joins its original process even before startup
completes; a later call advances the same shutdown and cannot start another daemon.

An interrupt or termination signal asks every child to stop, then waits for
their exits. Unconfirmed shutdown keeps the Server and lock alive; restore the
failed resource and signal again. A sent signal is never exit evidence.

## Control protocol

`NewClient` validates the socket address without connecting. Each operation opens
its own connection, verifies the physical authority directory and is fully
validated and encoded, including its byte limit, before dialing. The client and
runner come from the same release; the protocol carries no version.

Requests are `{operation, params}`; the operation alone selects the parameter
type and unknown, missing or null fields are refused. A reply is `{result,
error}`: the result has the one type that its operation declares, and an
observation may stand beside a failure. The client and the Server read the same
declaration of each operation.

| Operation | Purpose |
| --- | --- |
| `Identity` | The runner incarnation; record it as the execution Realm |
| `Fence` | Advance the Host epoch after older launches settle |
| `Launch` | Create one attempt's child |
| `Attach` | One framed stdio stream per attempt |
| `Inspect`, `CloseAttempt` | Read or close an attempt by its `AttemptRef` |
| `AcknowledgeExit` | Hand a committed exit proof back to the runner |
| `ProveAbsent` | Prove a request never reached this runner |

`AttemptRef` binds the attempt ID and creation epoch to the runner incarnation.
A replacement runner can replay a terminal receipt but cannot act for its
predecessor. Error categories: `frame.ErrProcessUnavailable` means that exact
child exited, was not created or no longer accepts an attachment;
`frame.ErrClosed` means the runner is closing; `ErrUnknown` keeps a missing exit
conclusion. None of them replaces an exit receipt.

## Launch

A launch request carries an absolute executable, its SHA-256 digest, arguments,
working directory, environment and configuration and credential revisions.
`LaunchRequest.Validate` owns admission: paths, arguments and environment must be
valid UTF-8 without NUL. There is no PATH lookup or shell. Only supplied
environment variables reach the child (an empty list on Unix means an empty
environment); values are never persisted, and diagnostics omit arguments and
environment. Shell arguments must exclude secrets.

The runner verifies a read-only executable copy in a private directory, keeps the
declared basename and passes the declared command as `argv[0]`. The copy lives
until the child's Wait completes. Every pre-start failure releases it. On Linux,
the runner waits for concurrent forks to release inherited write handles before
executing the verified copy. The private filesystem must support flock locks.

The attempt record is synced to disk before the first creation effect, and one
attempt never creates twice. `Launch` returns the runner's `Observation`:

- An error that is `ErrNotDispatched` proves the narrower local fact that this
  invocation never wrote its request. Once a write starts, a missing reply stays
  unknown. Drivers never retry creation.
- `NotCreated` is a durable terminal result for capacity refusal, cancellation
  before creation and other pre-start failures. The identity stays refused.
- `Exited` requires the child's actual Wait and exit code.

Unresolved identities and exits awaiting handoff occupy capacity. After the Host
commits the exit proof and acknowledges it, the terminal record moves to a small
disk receipt outside the budget. Attempt IDs are global; reusing one with another
epoch or request conflicts. A failed journal write keeps the observation in
memory, withholds its proof and fences creation until storage recovers. A runner
reopened from disk needs a newer epoch before creating again.

Only an absent journal starts empty; a malformed one is never repaired into an
empty history.

## Attachment

`Attach` returns one `io.ReadWriteCloser` built from a control connection and a
stdin/stdout stream connection. Control is admitted first and carries no payload
after its acknowledgement, so it stays an independent liveness signal. Control
loss, cancellation or the end of stdout closes both and requests the attempt's
close. Taking control transfers the only stdout reader; a reader already
connected may drain final output after the child exits.

## Absence and recovery

`ProveAbsent` checks the exact runner identity, a synchronized fence beyond the
attempt's epoch and ledger absence under one lock. An identity read or a
not-found close is not this proof.

A surviving runner can close and join its children after the Host reconnects. A
crashed runner's new incarnation keeps unfinished attempts as Unknown and never
acts on old PIDs; a new epoch cannot turn that into exit evidence.

## Process groups

The default proof covers the direct child's Wait. On Linux, `-cgroup-root`
names a delegated cgroup v2 directory: each attempt starts in its own group via
`CLONE_INTO_CGROUP`, closes with `cgroup.kill`, and needs both Wait and an empty
group before releasing. On Windows, `-windows-jobs` assigns the suspended child
to a Job Object and waits for zero active processes. Delegation must stop
plugins from leaving their group. Children still run with the runner's OS privileges.
