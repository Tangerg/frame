# Plugin hosts

`host.New` creates the owner of installations, contract registration, provider
selection, preparation and accepted Uses. It never selects an alternative after
a binding has been admitted. The package depends only on the Frame kernel and
pure values; process, browser and persistence adapters depend on it.

## Handles and authority

`Host` and `Admission` are value handles to private owners. Copies share one
catalog, generation sequence, recovery barrier and scope authority. `Config` calls
`Authority.BindHost()` once. An `Admission` is volatile; a `Durable` authority
such as the SQLite Store also owns the creation epoch, installation persistence
and execution protection, so the Host derives its gate and epoch from it.

Trusted mutations enter through `Admission.Admit`. During recovery,
`Admission.Recover` gives its callback a maintenance context; read the evidence
needed to clear the barrier there. Either context authorizes work only during
its callback. A ScopeGrant reads its original generation; fencing a scope
cancels everything started under it.

## Contracts and installations

Parse each contract file entry with `frame.ParseDeclaration(ref, descriptor)` and
call `h.Register(declarations...)` once. A conflict rejects the whole batch; a
typed declaration also binds its local Go type.

Define each native release once with `frame.Define` and reuse its `frame.Plugin` handle for other
installations, updates and recovery. Driver-only definitions are reconstructed
from the immutable release and its declarations.

Every installation mutation follows one lifecycle: preflight, durable commit,
scope projection and retirement. Create requires absence; update,
enable, replace and remove require an existing installation. A committed outcome
survives a failed local reconciliation. Reinstalling or re-enabling requires a
fresh plan even when release and configuration are unchanged. Each transition
takes the caller's intent, which Host hands unchanged to the durable store as
`InstallationChange.Intent`, so a business owner commits its own writes in the
same transaction.

`Update` returns the affected instance IDs, including consumers under other
installations and instances already draining; wait on them with
`WaitInstanceRetired`. `Observations` names the direct consumer and Use holders
of each instance and its close outcome.

A change refused with `ErrInUse` carries `InstallationUseConflict` (Use ID,
admitted graph and dependency) or `RetainedDependencyConflict` (business owner
and release). Register business owners through `Config.UseOwners` or
`Admission.RegisterUseOwner`, binding each reader to its own store.
`Admission.Retained` reads current records without changing admission; only the
destructive `CheckUnused` can require recovery when it cannot prove the
installation unused.

`Restore(ctx, plugins)` projects committed installations from the durable
authority in one maintenance admission after every original instance and Use has
retired with exit proof. On reopen, restore the catalog and the other owners
before clearing the recovery barrier through `Admission.Recover`.

## Activation and Uses

`h.Plan(ctx, request)` resolves declarations without starting code. A
`PlanRequest` names the exports a Use can borrow and the units that need no
export, the Realm in which a Realm-bound driver prepares them, and explicit
choices for slots their units leave open. The other verbs consume the plan:

- `Acquire`, `With` and `WithUse` prepare what the plan still needs and admit a
  Use.
- `Activate` only prepares. The plan it returns names the executions that
  finished; pass that one to `Acquire` to use exactly those.
- `Start` prepares a plan with one root unit, such as a background entry, and
  returns the handle that stops it.

`plan.Snapshot()` gives serializable routing data. A changed candidate set or
replacement instance makes a plan stale even when a fresh plan has the same
routing data. So does a unit that is withdrawn while the plan still prepares.
The verb then returns `ErrStaleBinding`, and the caller can plan again.
`ErrFenced` means that the caller's own grant does not authorize the request.
Callers that need the same unit share one preparation: if the scope it runs
under is fenced, the other callers see a stale binding.

Each root unit in a plan names one execution. A portable snapshot may offer
the same unit in several Realms. Select one of those executions before
calling `Capture`. Combining roots from different executions of that unit
returns `ErrAmbiguous`, even across separate selections.

Native units receive `frame.Setup` from the author SDK. A driver receives
`host.Setup` to inspect the admitted binding and revalidate its authority.
Both return the complete export set from preparation.
Use `[]frame.ImportDeclaration{input.Declaration()}` and
`[]frame.ExportDeclaration{output.Declaration()}` in the unit. The same slots
read the bound input with `input.Get(setup)` and supply the implementation
with `output.Value(implementation)`. All non-event exports require a
non-nil implementation, including values held in Go interfaces. The Host checks
the entire set for missing implementations before calling a driver validator.
The same requirement applies to dynamic publications. `OrderExports` matches
the complete batch, putting declared exports in declaration order followed
by additional Point members in the order returned by the driver.

Import resolution:

- Automatic service selection that finds several providers fails with
  `ErrAmbiguous`; a required absence fails with `ErrUnavailable`; an invalid
  explicit cardinality with `frame.ErrInvalid`. Point collections accept many
  providers in explicit order.
- `ImportDeclaration.Fixed` wires a slot to exact exports; an explicit empty
  slice pins an optional slot to absence. Packages declare only `ImportRequirement`.
- A refusal exposes `host.ImportFailure` through `errors.As`, holding the
  consumer, declaration and provider set from that resolution.

A root Use takes its Realm from its plan. `AcquireRecord` names the Realm,
because an accepted graph carries none. A stale answer ends that attempt and
leaves the record as it was: join the departing instance with `WaitUnitDrain`
and acquire the record again. `ValidateBindingUnder` reports whether the current
installations still accept its binding.

Set `UseConfig.ExecutionID` only when delegating to an execution that can
outlive the Host; that delegation needs durable approval. Child admission takes
the original Use and inherits its scope, Realm and execution. `WithUse` owns its
callback and cleanup locally.

`use.RootInstance(ctx, source)` returns the exact root execution held by
that Use, including when the Host restored a record. Watch `ref.Withdrawn`
to remove the instance from discovery. An accepted Use can keep serving
until it closes. Release it before joining `WaitInstanceRetired(ctx, ref.ID)`.
For an activation that knows only the destination slot, `WaitUnitDrain`
joins the retiring occupant across release changes. It leaves an active
instance alone. Neither observation authorizes a call.

A delegated Use has two release facts: its Lifetime proves resource release and
execution protection settles the durable approval. `ApproveUse` reports
`CommitState` separately from its error; `NotCommitted` creates no settlement
obligation, while an indeterminate result or panic requires recovery and
settlement of the same approval.

- `Use.Lifetime().CloseOutcome()` reads physical exit evidence.
- `Use.Close` joins both facts and reports a pending retirement while settlement
  is still running or failed. Each caller observes the attempt it joined.
  A failed attempt returns `frame.ErrUnconfirmedRelease` with the cause.
  A later explicit close retries with the same approval and proof.
- `Use.WaitRetired` joins full retirement across retries. `Host.ObserveUse`
  reads physical exit and the outstanding failure while the Host holds the Use.
- Close errors compose with `CloseCauses.Join`, keeping shared failure identities.

A Use observes its business owner, Host and ScopeGrant directly; cancelling any
of them starts its close. Existing Uses keep their permission when a provider
starts draining, but new admission requires current membership of the whole held
provider closure. A captured consumer cannot extend access to a provider
started with another ScopeGrant. Every such provider, including a transitive
one, requires the original grant and generation.

Stopping the last start claim or calling `RetireInstance` withdraws that
execution and its direct and transitive consumers together. Other executions
of the same installation stay available. `Retire` withdraws the installation's
executions and their consumers across Realms. The consumers release their
holds only after their own resources have exited.

## Catalog, Points and Events

Catalog membership alone decides visibility. Each Point publication captures its
metadata as immutable JSON; typed reads decode their own Go values and wire
consumers use `CandidateRef.MetadataJSON()`. Withdrawing a publication drops the
catalog reference and frees its publication slot. An accepted Use keeps the
value until release. `Publish` returns only after it changed the catalog or
failed, so a caller never has to repeat it to learn its outcome. Watches keep
their owner's cancellation cause after the stream closes.

`Capture` records the contract, rule and number of ordered roots for each
selection, including empty groups. Changing the grouping changes the binding
identity. Regenerate development records that depend on earlier selection
digests. Service descriptors and setup identities are independent of this
consumer choice.

Keep the selection handle passed to `Capture`. Use `Borrow` to call just
its implementations in the selected order. Use `Selection.Members` or
`Selection.One` inside `Host.With` to also read fresh metadata. Only a
metadata read can fail because of the metadata decoder.

An Event route connects two exact objects in admitted Uses. Each delivery holds
its Use and Work and checks them before and after application code.

## Internal invariants

Membership is the only withdrawal state; confirmed completion wins over
cancellation of an observer's wait; a Lifetime's original context is its only
cancellation cause; successors are admitted only after actual release proof.
