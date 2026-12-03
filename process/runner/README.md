# Local process runner

The runner owns actual direct child processes and their `os.Process.Wait` identity.
It does not select providers, manage installations, keep a second dependency graph,
or decide plugin business results. The Host records an exact durable StartAttempt
before calling Launch.

Attachment checks the original attempt's runner identity and epoch before its
availability. `ErrUnavailable` means that exact child has exited, was not created,
or is no longer accepting an attachment. `frame.ErrClosed` means the runner
itself is closing. `ErrUnknown` retains a missing exit conclusion; none of these
errors substitutes for the original exit receipt. Control replies preserve these
categories, including the `unavailable` code, on both attachment channels.

Build `./cmd/frame-runner` and start it with an absolute private `--directory`
and `--socket` within that directory. The runner holds the original directory
for all journal operations. Unix locks the directory inode to exclude concurrent
owners. Windows holds a separate lock file inside the original directory and
denies other opens for writing or deletion of that file during ownership.
Journal, receipt and snapshot operations use that pinned directory; renaming it
cannot redirect an old runner's writes or cleanup into a new authority. A changed
directory pathname fences new creation and socket publication while the original
child handles retain their cleanup and durable exit path. Do not move live state
directories as an operational handoff: shutdown must release the original owner.
On Unix the control socket has mode 0600. Windows uses a local named pipe
admitted to the current user. The configured socket path names the pipe from the
physical directory identity and the final path component. A Windows client
authenticates the owner of the original pipe handle before dispatch. Keep the
NTFS directory under a trusted local parent. The runner creates a missing final
directory with a private inheritable ACL, holds it against replacement, and
commits journal and receipt names with write-through moves.
The complete socket pathname must fit the platform's Unix address capacity.
Daemon construction, listeners and clients refuse an overlong path explicitly
before creating state or interpreting it as a missing authority. Configure a
shorter private state directory; the runner does not create another temporary
socket namespace or silently switch transports.

`Server.Listen` publishes the control socket under that Server's directory lock.
`Serve` accepts only its original Server's listener. A live publication cannot be
replaced, and a closed Server cannot publish another endpoint. Shutdown joins the
listener and accepted connections before releasing the directory lock. An old
listener's later `Close` cannot remove a successor's pathname.

Daemon `Close` joins its original process even when startup has not completed.
An interrupt delivered by that close is an expected stop only after the original
Wait observes the matching exit. A process that already crashed keeps its original
exit diagnostic. If shutdown retains unconfirmed resources, restore them and call
`Close` again to advance that same process's shutdown. A cancelled wait leaves the
original owner active; later calls cannot start or substitute another daemon.

Server shutdown seals creation before advancing each original child's close.
A rejected Kill leaves the close request pending and the directory authority held;
a subsequent `CloseAttempt` or `Close` advances the same process handle. Sending a
signal is not exit evidence. Only the original Wait observation permits releasing
the child and its executable snapshot. Unconfirmed shutdown retains its owner and
lock even when the caller drops the Server handle. A Wait without an exit
observation remains Unknown and cannot hand authority to a replacement runner.

`NewClient` validates the static socket address without connecting. Every control
operation opens its own connection and verifies the physical authority directory.
Each private control request has an `operation` and a required `params` object.
The selected operation alone determines the parameter type. Missing, null or
foreign fields are rejected before dispatch; responses require complete typed
evidence, including an explicit `fenced` boolean in every identity. The client
and runner must come from the same release; the control protocol carries no version.
The client API is `NewClient`, `Identity`, `Fence`, `Launch`, `Attach`, `Inspect`,
`CloseAttempt`, `AcknowledgeExit` and `ProveAbsent`. `Identity` identifies the actual runner incarnation. Record that
identity as the execution Realm, and verify the returned running observation before
publishing any plugin export. `Fence` advances the approved Host epoch only after
older Launch operations have settled. Old processes retain their original close
path. `Attach` returns an `io.ReadWriteCloser` suitable for a framed stdio stream
transport. There is one attachment per attempt; disconnect begins its original exit.
The attachment owns a control connection and a separate stdin/stdout connection.
Control is admitted first and carries no payload after its acknowledgement, so
child stdin backpressure cannot conceal a disconnected Host. The stream joins
that original attachment; a missing, closed or already connected attachment
refuses it. Control loss, server cancellation or completion of stdout forwarding
closes both connections and requests the original attempt's close before joining
the forwarding workers. Stdin may stop while the child still has output to deliver.
Control remains the attachment's independent liveness signal during either copy.
`Attach` still returns one `io.ReadWriteCloser`; its `Close` releases both connections.
The private runner protocol now uses `attach_control` and `attach_stream`; the
former single-connection `attach` operation is removed.

Taking the control attachment transfers the sole stdout reader before its reply
is sent. Failed acknowledgement, stream completion and cancellation all close
that same reader. If the child exits before its data connection joins, the control
attachment closes too; an already connected reader may drain the final output.
Child exit and output-pipe release remain separate resource obligations.

Launch accepts an absolute executable, its exact SHA-256 digest, explicit arguments,
working directory and environment, plus configuration and credential revisions.
`runner.CommandSpec` carries the command, executable digest, arguments,
environment and directory from source resolution through OS creation. The
driver captures these values when the source returns. The Host supplies the
configuration digest, and the source supplies its opaque credential revision.
Program paths, arguments and environment entries must be valid UTF-8 without NUL.
The request owns this admission through `LaunchRequest.Validate`. Both the driver
and runner validate before recording their respective responsibility, and the
control encoder never replaces malformed bytes with a different character.
Before launch, the runner verifies a read-only copy in a private directory.
The copy retains the declared program's basename and the child receives the
declared command path as `argv[0]`. Multi-call binaries can use either name to
select the approved operation. Windows adds `.exe` to extensionless filenames.
There is no PATH lookup or shell interpretation. Environment values are
not persisted or included in the journal digest; credential revisions identify a
changed injection. Only explicitly supplied environment variables enter the child.
On Unix an absent or empty list starts it with an empty environment. Windows
requests must explicitly supply `SystemRoot`, and environment names are
case-insensitive. Start the Windows runner separately and connect with
`NewClient` or use `Server` inside an application that owns the runner's
lifetime. The managed Windows profile covers Go stdio and direct-child exit.
Shell arguments must exclude secrets. Diagnostics omit arguments and environment
values.

The launch attempt retains its executable snapshot until `Start` succeeds. Every
pre-start failure releases that snapshot and returns any cleanup failure with the
creation error. Successful creation transfers cleanup to the original child Wait;
its completion releases the snapshot before publishing the terminal observation.
Snapshot cleanup diagnostics remain visible in that observation without changing
the direct-child exit proof.

The runner checks its launch context again after snapshot verification and before
process creation. Cancellation during preparation settles the already reserved
attempt as the original runner's durable `NotCreated` observation and releases
the snapshot. It cannot produce `NotDispatched` evidence for an accepted request.
After creation, cancellation still requires the original child's close and Wait.

`Launch` returns a `LaunchResult`. Its observation is the original runner's known
state; `NotDispatched(request)` is narrower evidence from this particular local
invocation, bound to its complete request. Cancellation, encoding refusal and a
failed connection before any write can establish that local fact. Once a write
starts, missing or interrupted replies remain unknown. A nondispatched retry
cannot disprove acceptance of an earlier call with the same attempt ID. The
process driver retains its unique original call and never retries creation to
obtain a different answer.

`NotCreated` is a durable terminal observation from the original runner. Capacity
refusal and failures before child creation retain the original request digest and
proof in the existing receipt store. They consume no active-attempt slot, and the
same identity remains refused after capacity becomes available or the runner
restarts. `Exited` requires an actual original child Wait and an exit code. Both
terminal variants can produce an `ExitReceipt`, whose state is part of its exact
acknowledgment identity. Receipt or journal persistence failure withholds proof,
retains the original terminal observation and fences creation.

The attempt record is synchronized to disk before the first creation effect. The
same attempt never creates twice, including after a failed start or completed exit.
Repeated requests return its original result, current state or Unknown. Capacity is
explicit: unresolved identities and exits awaiting handoff occupy a slot. The Host
commits the exact exit proof before acknowledging it. The runner then moves the
original terminal record to a disk receipt outside the capacity budget. A repeated
launch reads the same receipt, and an existence check cannot mistake it for a
never-created child. Attempt IDs are global, so a small disk receipt containing
the request digest and terminal observation survives later creation epochs and
runner restarts. Reusing the ID with another epoch or request is a conflict.
A crash between handoff and confirmation is reconciled by repeating that exact
acknowledgement against the original state directory.
This journal format and the corresponding private Host schema require fresh state.
Only an absent journal creates an initial empty record. Existing journals must
carry their epoch and complete attempts object, with valid observations
no newer than the retained epoch. Missing or null fields are rejected before
restoration or persistence; a malformed file is not repaired into an empty history.

The client validates and encodes the complete control request, including its
newline and byte limit, before dialing or starting a daemon. The receiver
validates the decoded request before dispatch. `AttemptRef` owns attempt
identity constraints. `ExitReceipt` owns terminal receipt validity.
The process driver checks only the receipt's
association with its original durable attempt, without defining terminal states.
The private control response is one result variant admitted against the requested
operation: acknowledgment, identity, observation or absence proof. Acknowledgments
carry explicit `true`; null, missing results and results for another operation
are refused. Only an observation can accompany a failure response.

A failed journal write does not erase the original Wait observation or a known
failure before process creation. The original attempt holds the terminal observation and its proof identity.
Until that record is durable, inspection withholds the proof and the runner
refuses acknowledgement. Inspection, close,
replay of the same launch, or a later
durable fence can commit that original observation after storage recovers.
Creation remains fenced, but a durable exit can complete its exact handoff without
a new creation epoch. Shutdown retains directory authority until pending terminal
observations are durable. If the Runner itself crashes first, its uncommitted
memory cannot establish exit after restart.

An interrupt or termination signal starts the executable's shutdown. It requests
every original child to stop before waiting for their exits. If shutdown remains
unconfirmed, the executable reports the failure and keeps that same Server
and directory lock alive. Restore the failed resource, then send another interrupt
or termination signal to advance the original shutdown. The executable exits only
after the original authority can be released; a nonzero exit code cannot preserve
an uncommitted Wait observation.

`ProveAbsent` covers a Host attempt whose creation request never reached this
original runner. It checks the exact runner identity, a synchronized fence beyond
the attempt's epoch and ledger absence under the same lock. An earlier identity
observation or `CloseAttempt` returning not found is not this proof. A different
runner, an unfenced epoch or a present attempt cannot establish non-creation.
When a new fence cannot be confirmed, creation and absence proofs stay sealed.
Retry the same epoch with the original runner after storage recovers. A runner
reopened from disk requires a newer epoch before admitting creation.

A surviving runner can terminate and join its owned direct child after the Host
reconnects. If the runner itself crashes, its new incarnation preserves unfinished
attempts as Unknown and never acts on their old PIDs. A new epoch cannot turn that
uncertainty into exit evidence. Inspection and close remain available while new
creation is fenced. The framework keeps the original execution protection until a
supported trusted proof is available.

The default release proof covers the original direct child's Wait. On Linux,
configure `-cgroup-root` with a private delegated cgroup v2 directory. The
runner creates one group for each attempt and starts the original child in it
with `CLONE_INTO_CGROUP`. Close requests use `cgroup.kill`. Terminal evidence and
executable release require both the original Wait and the kernel's empty-group
observation. The configured directory must allow the runner to create groups and
use those kernel operations. On Windows, `-windows-jobs` creates one Job Object
per attempt. The runner assigns the suspended original child before resuming it,
requests shutdown through the Job Object, and retains the executable until the
kernel reports zero active processes in the original job. Other systems use the
direct-child proof.

Group membership is the boundary. Linux delegation must prevent plugins from moving
themselves or other members out of the group if those plugins are allowed access
to cgroup management. This execution profile still runs the executable with its
ordinary OS privileges. The original runner must survive to observe and publish
completion of the original group.

Launch, Inspect, Attach and CloseAttempt take the original AttemptRef, which binds the
attempt ID and creation epoch to the approved runner incarnation. Inspect compares
the reference with the stored observation, including when reading a terminal receipt.
The client admits a returned observation only for the requested reference. A replacement
runner can replay an immutable terminal receipt, but cannot create an attempt
on behalf of its predecessor. State and socket paths must have trusted owners
and be protected from replacement by other users. Root-owned sticky temporary
directories may contain the private runner directory.
