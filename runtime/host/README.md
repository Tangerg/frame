# Host

Package `host` installs plugins, selects the providers of their imports, runs
their units and lends their exports to callers. It imports only the Frame SDK.
An application adds the drivers and the storage that it needs.

Without an `Authority` a Host forgets everything when it closes. A
[SQLite store](../sqlite/README.md) keeps its installations and protects the
executions that outlive the process.

`Config.Log` receives why a request of a plugin process or a page failed. The
process or page gets only the kind of the failure, because the text of an error can
contain what only the Host may know.

`Admission` applies changes one at a time. `Admission.OpenScope` returns the
`ScopeGrant` that every Use needs. Fencing the scope ends all work that started
under it.

## Install

1. Pass every contract that the Host accepts to one `Register` call. A conflict
   refuses the whole call. `frame.ParseDeclaration` reads a published contract.
2. `Install` a plugin that `frame.Define` returned. Installations can share it.
3. If a change fails, ask `InstallationConclusion` whether it was committed, was
   rejected or needs recovery. A committed change stands, even when a later local
   step failed.

An installation cannot be removed or get another release or configuration while
it is in use. The `ErrInUse` error is an `InstallationUseConflict` for an open
Use and a `RetainedDependencyConflict` for a business record. Register a
`UseOwner` for each store whose records name a release.

`Update` returns the instances that it withdrew, including consumers in other
installations. `WaitInstanceRetired` waits for one of them. `Observations` shows
what still holds it.

`Intent` reaches the durable store unchanged. An application can use it to write
its own rows in the transaction of the change.

## Plan and use

`Plan` resolves a `PlanRequest` without starting code.

| Call | Effect |
| --- | --- |
| `Acquire`, `With`, `WithUse` | Prepare what the plan still needs and admit a Use. |
| `Activate` | Only prepares. `Acquire` the plan that it returns to use exactly the instances that it prepared. |
| `Start` | Prepares a plan with one root unit, such as a background entry, and returns the handle that stops it. |

`ErrStaleBinding` means that a candidate or an instance of the plan has changed.
Plan again. `ErrFenced` means that the caller's own grant does not permit the
request. Callers that need the same unit share one preparation. If the scope that
it runs under is fenced, the other callers get `ErrStaleBinding`.

`Plan` refuses a slot that it cannot bind. The error is an `ImportFailure` that
names the slot:

- `ErrAmbiguous`: a service slot has several providers. Name one in `Choices`.
- `ErrUnavailable`: a required slot has no provider.
- `frame.ErrInvalid`: the slot does not accept that number of providers.

A Point slot takes every provider, or the chosen ones in the order of the choice.

### Points

1. `Snapshot` reads the members of some Points at one moment.
2. `Select`, `SelectOne` or `SelectMany` records which members the application
   chose, and by which rule. The rule is part of the identity of the binding.
3. `Capture` turns selections from that Snapshot into a plan.
4. `Borrow` passes the values of one selection to a callback, in the selected
   order. `Selection.Members` inside `With` also decodes their metadata, so only
   that read can fail because of metadata.

A Snapshot shows native members only to consumers in their own Realm, and
portable members to every consumer. A unit can offer the same member from several
Realms. Members from two instances of one unit cannot enter the same plan, and
`Capture` then returns `ErrAmbiguous`.

### Uses

A Use ends when its owner, its scope or the Host ends. A withdrawn provider keeps
serving the Uses that already hold it. `AcquireChild` inherits the scope, Realm
and execution of its parent.

`AcquireRecord` acquires the binding of a stored business record. After
`ErrStaleBinding` the record is unchanged: wait for the old instance with
`WaitUnitDrain` and acquire it again.

Set `UseConfig.ExecutionID` only for an execution that can outlive the Host. Such
a Use closes in two steps: it releases its resources, then it settles its stored
approval. If the settlement fails, `Use.Close` returns
`frame.ErrUnconfirmedRelease`, and another call tries again. `Use.WaitRetired`
waits for both steps across retries. `Host.ObserveUse` reports them separately. A
failed acquisition takes both steps before it returns.

### Withdraw an instance

Stopping the last handle from `Start` withdraws the instance and its consumers.
`RetireInstance` does the same for any instance, and `Retire` for every instance
of an installation. A consumer always releases before its providers.

`Use.RootInstance` names the instance behind a root. Watch its `Withdrawn` channel
to remove the instance from discovery in time. Close your own Use before you wait
for `WaitInstanceRetired`.

## Write a driver

A driver receives a `host.Setup` and returns the complete set of exports. Every
export except an event needs an implementation. A driver must not choose other
providers. Call `Setup.ValidateCurrent` before you expose a prepared execution,
because the approval can end while the driver works.

`OrderExports` puts the declared exports in declaration order. The other members
of a declared Point follow in the order that the driver returned.
