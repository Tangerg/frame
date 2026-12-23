import { RealmError } from "./error.js";
import { captureProtocol } from "../protocol-capture.js";
import {
  Lifetime,
  Point,
  Event,
  sameContract,
  type Awaitable,
  type CloseOutcome,
  type Imports,
  type Setup,
  type Unit,
} from "@frame/sdk";
import { parseJSON } from "@frame/sdk/json";
import type {
  AcquireRequest,
  Authority,
  CloseProof,
  Execution,
  LocalExport,
  LocalPlan,
  PreparedObject,
  Poll,
  PollRequest,
  RealmID,
  RemoteImport,
  RouteGrant,
  UseGrant,
} from "../protocol.generated.js";
import { decodeProtocolValue, PROTOCOL } from "../protocol.generated.js";
import { ControlChannel, type ConnectionState, type HostControl } from "./control.js";
import { observePromise } from "../promise-observation.js";
import { exportKey, sameAuthority, sameExecution, sameScope } from "./identity.js";
import { Publication, type PublicationChannel, type PublicationHandle } from "./publication.js";
import { ProofOutbox } from "./outbox.js";
import { UseAdmission, type Use } from "./use.js";
import {
  ExecutionResources,
  type AdmittedUnit,
  type ExecutionHandle,
  type ObjectResource,
  type UnitResource,
} from "./execution.js";

export interface RuntimeOptions {
  readonly authority: Authority;
  readonly realm: RealmID;
  readonly control: HostControl;
  readonly proofCapacity: number;
  load(plan: LocalPlan, lifetime: Lifetime): Awaitable<Unit>;
  remote(binding: RemoteImport, lifetime: Lifetime): Awaitable<NonNullable<unknown>>;
}

export interface EventRoute<T> {
  dispatch(payload: T): Promise<void>;
  close(signal?: AbortSignal): Promise<CloseOutcome>;
}

function eventRouteView<T>(
  use: Use,
  state: { listener?: (payload: T, signal: AbortSignal) => Awaitable<void>; admit?: () => void },
): EventRoute<T> {
  use.lifetime.cleanup(() => {
    state.listener = undefined;
    state.admit = undefined;
  }, "event-handler");
  return Object.freeze({
    dispatch: async (payload: T) => {
      if (!state.listener || !state.admit) throw new RealmError("closed", "event listener is closed");
      state.admit();
      const captured = state.listener;
      await use.lifetime.run((signal) => captured(payload, signal));
    },
    close: (signal?: AbortSignal) => use.close(signal),
  });
}

export class Runtime {
  readonly #realm: RealmID;
  readonly #authority: Authority;
  readonly #load: RuntimeOptions["load"];
  readonly #remote: RuntimeOptions["remote"];
  readonly #outbox: ProofOutbox;
  #channel: ControlChannel;
  // The latest channel to replace the current one, until it has read the Realm.
  #replacement?: ControlChannel;
  #connection: ConnectionState = "connected";
  #executionProjectionRevision = 0;
  #executions = new Map<string, ExecutionResources>();
  #uses = new Map<string, UseAdmission>();
  #admissions = new Map<string, UseAdmission>();
  #closing?: Promise<readonly CloseOutcome[]>;

  constructor(options: RuntimeOptions) {
    const { realm, authority, control, load, remote, proofCapacity } = options;
    if (typeof load !== "function" || typeof remote !== "function")
      throw new TypeError("runtime loaders must be functions");
    this.#realm = decodeProtocolValue("RealmID", realm);
    this.#authority = captureProtocol("Authority", authority);
    this.#load = load.bind(options);
    this.#remote = remote.bind(options);
    this.#outbox = new ProofOutbox(proofCapacity);
    this.#channel = new ControlChannel(control);
  }

  get control(): HostControl {
    return this.#channel.control;
  }
  get connection(): ConnectionState {
    return this.#connection;
  }
  get pendingProofs(): readonly CloseProof[] {
    return this.#outbox.pending;
  }

  observeProofs(recorded: () => void, signal: AbortSignal): void {
    this.#outbox.recorded.addEventListener("recorded", recorded, { signal });
  }

  #assertConnected(): void {
    if (this.#connection !== "connected")
      throw new RealmError("unavailable", "runtime accepts no new framework work on this control channel");
  }

  #assertCurrent(channel: ControlChannel): void {
    this.#assertConnected();
    if (channel.retired) throw new RealmError("unavailable", "work belongs to a retired control channel");
  }

  async prepare(received: LocalPlan): Promise<ExecutionHandle> {
    const plan = captureProtocol("LocalPlan", received);
    const existing = this.#executions.get(plan.execution.id);
    if (existing) {
      existing.verify(plan);
      return this.#resumePreparation(existing, this.#channel);
    }
    this.#assertConnected();
    if (plan.protocol !== PROTOCOL)
      throw new RealmError("contract_mismatch", "plan uses an unsupported browser control protocol");
    if (!sameAuthority(plan.authority, this.#authority) || plan.realm !== this.#realm)
      throw new RealmError("permission_denied", "execution belongs to another authority or realm");
    const entry = new ExecutionResources(plan, this.#executions, this.#outbox, () =>
      this.#forgetExecution(plan.execution.id),
    );
    this.#executions.set(plan.execution.id, entry);
    return this.#resumePreparation(entry, this.#channel);
  }

  #resumePreparation(entry: ExecutionResources, channel: ControlChannel): Promise<ExecutionHandle> {
    return entry.prepare(channel, async () => {
      // A closing execution prepares nothing more; it only settles an admission.
      if (!entry.lifetime.closing) this.#assertCurrent(channel);
      else if (!entry.admission.pending) throw new RealmError("stale_binding", "original execution is closing");
      if (!entry.prepared) await this.#prepare(entry, channel);
      this.#assertCurrent(channel);
      const view = await entry.submitReady(channel);
      this.#assertCurrent(channel);
      return view;
    });
  }

  async #prepare(entry: ExecutionResources, channel: ControlChannel): Promise<void> {
    const admit = () => entry.admission.resolve(channel);
    const decision = await (entry.lifetime.closing ? admit() : entry.lifetime.run(admit));
    if (decision !== "admitted") {
      await entry.lifetime.close();
      throw new RealmError("stale_binding", "host admission does not authorize preparation");
    }
    try {
      this.#assertCurrent(channel);
      entry.lifetime.assertOpen();
      const instance = entry.ownInstance();
      const objects = await entry.lifetime.run(() => this.#prepareUnit(entry, instance, channel));
      this.#assertCurrent(channel);
      entry.finishPreparation(objects);
    } catch (error) {
      await entry.lifetime.close();
      throw error;
    }
  }

  async #prepareUnit(
    entry: ExecutionResources,
    { unit, lifetime: owner }: UnitResource,
    channel: ControlChannel,
  ): Promise<PreparedObject[]> {
    const live = () => {
      this.#assertCurrent(channel);
      owner.assertOpen();
    };
    live();
    const definition = await owner.run(() => this.#load(entry.plan, owner));
    live();
    entry.verifyDefinition(definition);
    const imports = await this.#bindImports(unit, owner, live);
    const context: Setup<Imports> = Object.freeze({
      imports: Object.freeze(imports),
      configuration: parseJSON(unit.configurationJson),
      lifetime: owner,
    });
    this.#assertCurrent(channel);
    const exports = await owner.run(() => definition.setup(context));
    live();
    if (!exports || Object.keys(exports).length !== unit.exports.length)
      throw new RealmError("contract_mismatch", "actual export set differs from its declaration");
    return entry.stageExports(definition, exports);
  }

  async #bindImports(unit: AdmittedUnit, owner: Lifetime, live: () => void): Promise<Record<string, unknown>> {
    const imports: Record<string, unknown> = Object.create(null);
    for (const binding of unit.imports) {
      if ("absent" in binding) {
        imports[binding.slot] = undefined;
      } else if ("local" in binding) {
        const object = this.#localObject(binding.local);
        if (!object) throw new RealmError("unavailable", "approved local provider has not prepared its export");
        imports[binding.slot] = object.value;
      } else {
        const implementation = await owner.run(() => this.#remote(binding.remote, owner));
        live();
        if (implementation === null || implementation === undefined)
          throw new RealmError("contract_mismatch", "remote import is missing its approved implementation");
        imports[binding.slot] = implementation;
      }
    }
    return imports;
  }

  #localObject(local: LocalExport): ObjectResource | undefined {
    const object = this.#executions.get(local.instanceId)?.objectNamed(local.name);
    return object && sameContract(object.reference.export.contract, local.contract) ? object : undefined;
  }

  hasPendingAcquisition(operationId: string): boolean {
    const admission = this.#admissions.get(operationId);
    return !!admission && !admission.use && !admission.lifetime.closing;
  }

  async acquire(received: AcquireRequest): Promise<Use> {
    this.#assertConnected();
    const request = captureProtocol("AcquireRequest", received);
    const entry = this.#useExecution(request.execution);
    const previous = this.#admissions.get(request.operationId);
    const admission = this.#admission(request, entry);
    const channel = this.#channel;
    if (previous && !previous.hasRequest) {
      const grant = await admission.lifetime.run((owner) =>
        channel.acquire((control, signal) => control.acquire(request, signal), owner),
      );
      this.#verifyGrantScope(grant, entry);
      admission.rememberGrant(grant);
      admission.bindRequest(request);
      return admission.resolve(channel, () => this.#materializeGrant(grant, entry, admission, channel));
    }
    admission.bindRequest(request);
    return admission.resolve(channel, async () => {
      let grant = admission.grant;
      if (!grant) {
        grant = await admission.requestGrant(channel);
        this.#verifyGrantScope(grant, entry);
        admission.rememberGrant(grant);
      }
      return this.#materializeGrant(grant, entry, admission, channel);
    });
  }

  /** Request a product-selected grant through this Realm's admission queue. */
  async acquireFrom(select: (signal: AbortSignal) => Promise<UseGrant>, owner?: AbortSignal): Promise<Use> {
    this.#assertConnected();
    const channel = this.#channel;
    const grant = await channel.acquire((_control, signal) => select(signal), owner);
    this.#assertCurrent(channel);
    return this.accept(grant);
  }

  async accept(received: UseGrant): Promise<Use> {
    this.#assertConnected();
    const grant = captureProtocol("UseGrant", received);
    const original = this.#admissions.get(grant.operationId);
    original?.verifyGrant(grant);
    if (original?.use) return original.use;
    const entry = this.#useExecution(grant.execution);
    this.#verifyGrantScope(grant, entry);
    const admission = this.#admission(grant, entry);
    const channel = this.#channel;
    const use = await admission.resolve(channel, () => this.#materializeGrant(grant, entry, admission, channel));
    admission.verifyGrant(grant);
    return use;
  }

  #useExecution(execution: Execution): ExecutionResources {
    const entry = this.#executions.get(execution.id);
    if (!entry || !sameExecution(entry.plan.execution, execution))
      throw new RealmError("stale_binding", "use requires an owned execution");
    return entry;
  }

  #admission(
    identity: Pick<AcquireRequest, "operationId" | "parentUseId" | "execution">,
    entry: ExecutionResources,
  ): UseAdmission {
    if (!identity.operationId) throw new RealmError("invalid_plan", "use operation identity is required");
    const original = this.#admissions.get(identity.operationId);
    if (original) {
      original.verifyIdentity(identity);
      return original;
    }
    let parent = entry.lifetime;
    if (identity.parentUseId) {
      const delegated = this.#uses.get(identity.parentUseId);
      if (!delegated || !sameExecution(delegated.execution, identity.execution))
        throw new RealmError("stale_binding", "delegated use requires its original local parent");
      parent = delegated.lifetime;
    }
    const reservation = this.#outbox.reserve(() => this.#forgetAdmission(identity.operationId));
    let lifetime: Lifetime;
    try {
      lifetime = parent.branch(`admission:${identity.operationId}`);
    } catch (error) {
      reservation.cancel();
      throw error;
    }
    const admission = new UseAdmission(identity, lifetime, reservation);
    this.#admissions.set(identity.operationId, admission);
    lifetime.observeExit((outcome) => {
      if (outcome.status !== "released" || admission.use) return;
      // No callable object was materialized. Its original parent or execution
      // proof covers any Host acceptance that did not become a local Use.
      reservation.cancel();
    });
    return admission;
  }

  #verifyGrantScope(grant: UseGrant, entry: ExecutionResources): void {
    if (
      !sameAuthority(entry.plan.authority, grant.authority) ||
      grant.realm !== this.#realm ||
      !sameScope(grant, entry.plan)
    )
      throw new RealmError("permission_denied", "use grant does not match this approved execution");
  }

  async #materializeGrant(
    grant: UseGrant,
    entry: ExecutionResources,
    admission: UseAdmission,
    channel: ControlChannel,
  ): Promise<Use> {
    // A durable acceptance receipt survives release. Only current authority may
    // admit a new local materialization after its terminal record was discarded.
    const owner = admission.lifetime;
    try {
      await channel.observe((control, signal) => control.validateUse(grant, signal), owner.signal);
    } catch (error) {
      if (error instanceof RealmError && (error.code === "closed" || error.code === "stale_binding"))
        owner.beginClose();
      throw error;
    }
    const existing = this.#uses.get(grant.id);
    if (existing && existing !== admission)
      throw new RealmError("invalid_plan", "a different admission already owns this use");
    const closing = channel.retired || owner.closing;
    const objects = new Map<string, ObjectResource>();
    const use = admission.materialize(grant, objects, () => this.#assertConnected());
    this.#uses.set(grant.id, admission);
    owner.observeExit((outcome) => {
      if (outcome.status !== "released") return;
      admission.reservation.record(entry.exitProof(outcome.closeId, { scopeKind: "use", useId: grant.id }));
      objects.clear();
    });
    try {
      if (closing) throw new RealmError("unavailable", "use admission arrived after its owner stopped accepting work");
      for (const reference of grant.objects) {
        const value = this.#localObject(reference.export);
        if (!value || value.reference.objectId !== reference.objectId)
          throw new RealmError("stale_binding", "use grant does not name an exact prepared object");
        value.lifetime.assertOpen();
        owner.dependsOn(value.lifetime);
        objects.set(exportKey(reference.export), value);
      }
    } catch (error) {
      owner.beginClose();
      throw error;
    }
    return use;
  }

  async publish<M, V>(
    execution: Execution,
    point: Point<M, V>,
    key: string,
    metadata: M,
    value: V,
  ): Promise<PublicationHandle> {
    this.#assertConnected();
    const entry = this.#executions.get(execution.id);
    if (!entry || !sameExecution(entry.plan.execution, execution))
      throw new RealmError("stale_binding", "publication execution is unavailable");
    return Publication.start(entry, { point, key, metadata, value }, this.#outbox, () => this.#publicationChannel());
  }

  #publicationChannel(): PublicationChannel {
    if (this.#connection !== "cleanupOnly") this.#assertConnected();
    return { channel: this.#channel, mode: this.#connection === "cleanupOnly" ? "cleanupOnly" : "connected" };
  }

  async route<T>(
    received: RouteGrant,
    event: Event<T>,
    listener: (payload: T, signal: AbortSignal) => Awaitable<void>,
  ): Promise<EventRoute<T>> {
    this.#assertConnected();
    const grant = captureProtocol("RouteGrant", received);
    const channel = this.#channel;
    const contract = await channel.observe((control, signal) => control.validateRoute(grant, signal));
    this.#assertCurrent(channel);
    if (event.ref.mode !== "native" || !sameContract(event.ref, contract))
      throw new RealmError("contract_mismatch", "local event route requires its approved native event contract");
    const use = await this.accept(grant.use);
    return eventRouteView(use, { listener, admit: () => this.#assertConnected() });
  }

  #forgetAdmission(operationId: string): void {
    const use = this.#admissions.get(operationId)?.use;
    if (use) this.#uses.delete(use.id);
    this.#admissions.delete(operationId);
  }

  #forgetExecution(id: string): void {
    this.#executions.delete(id);
    // Poll creates no execution obligation. Invalidating its older projection
    // avoids retaining an unbounded history of acknowledged execution IDs.
    this.#executionProjectionRevision++;
  }

  disconnect(): void {
    this.#replaceChannel(new ControlChannel(this.control));
  }

  /** Aborted observations can reenter, so the next channel takes charge before they end. */
  #replaceChannel(channel: ControlChannel): void {
    const retired = this.#channel;
    this.#channel = channel;
    if (this.#connection === "connected") this.#connection = "paused";
    retired.retire();
  }

  /**
   * The control takes charge once it has read this Realm. Until then, and after
   * a failure, the current one keeps serving. A later call supersedes this one.
   */
  async reconnect(control: HostControl): Promise<void> {
    const channel = new ControlChannel(control);
    const superseded = this.#replacement;
    this.#replacement = channel;
    superseded?.retire();
    try {
      await this.#synchronize(channel);
    } catch (cause) {
      if (!channel.retired) throw cause;
      throw new RealmError("unavailable", "control replacement was superseded", { cause });
    } finally {
      if (this.#replacement === channel) this.#replacement = undefined;
    }
  }

  /** Puts this channel in charge of a Runtime that reflects the projection it read. */
  async #synchronize(channel: ControlChannel, after?: string, owner?: AbortSignal): Promise<Poll> {
    const request: PollRequest = after === undefined ? {} : { after };
    const pending = await channel.observe((control, signal) => control.poll(request, signal), owner);
    channel.assertLive();
    if (pending.realm !== this.#realm)
      throw new RealmError("permission_denied", "control channel belongs to another realm");
    if (this.#channel !== channel) this.#replaceChannel(channel);
    if (pending.sealed && this.#connection !== "closed") this.#connection = "cleanupOnly";
    for (const fence of pending.fences) this.fence(fence.scopeId, fence.scopeGeneration);
    if (pending.sealed) for (const entry of this.#executions.values()) entry.lifetime.beginClose();
    // Closing work can reenter and retire this channel again.
    channel.assertLive();
    if (this.#connection === "paused") this.#connection = "connected";
    return pending;
  }

  /**
   * Scheduling stays in this observation's turn so an ACK cannot race its reservation.
   * A waiting poll is held by the Host until its projection gains work this channel has not scheduled from.
   */
  async poll(schedule: (plans: readonly LocalPlan[]) => void, wait = false, owner?: AbortSignal): Promise<void> {
    if (this.#connection === "closed") return;
    const channel = this.#channel;
    const executionProjectionRevision = this.#executionProjectionRevision;
    let plans: LocalPlan[];
    try {
      const pending = await this.#synchronize(channel, wait ? channel.projection : undefined, owner);
      channel.assertLive();
      plans = this.#adoptProjection(channel, pending, executionProjectionRevision);
    } catch (error) {
      // Its replacement owns admission now, so this channel can neither schedule nor pause it.
      if (owner?.aborted || channel.retired) return;
      this.disconnect();
      throw error;
    }
    schedule(plans);
  }

  // Stale observations cannot create executions, but already reserved admissions remain owned.
  // A stale projection was not scheduled from, so the next poll must read it again.
  #adoptProjection(channel: ControlChannel, pending: Poll, projectionRevision: number): LocalPlan[] {
    const current = projectionRevision === this.#executionProjectionRevision;
    channel.projection = current ? pending.revision : undefined;
    const plans =
      this.#connection === "connected" && current
        ? pending.plans.filter(
            (plan) => this.#admissible(plan) && !pending.fences.some((fence) => sameScope(fence, plan)),
          )
        : [];
    const observed = new Set(plans.map((plan) => plan.execution.id));
    for (const entry of this.#executions.values())
      if (entry.admission.pending && !observed.has(entry.plan.execution.id)) plans.push(entry.plan);
    return plans;
  }

  #admissible(plan: LocalPlan): boolean {
    const entry = this.#executions.get(plan.execution.id);
    return !entry || entry.admission.pending || !entry.lifetime.closing;
  }

  fence(scopeId: string, scopeGeneration: string): void {
    const fenced = { scopeId, scopeGeneration };
    for (const entry of this.#executions.values()) if (sameScope(entry.plan, fenced)) entry.lifetime.beginClose();
  }

  flushProofs(): Promise<void> {
    return this.#outbox.flush(this.#channel);
  }

  close(signal?: AbortSignal): Promise<readonly CloseOutcome[]> {
    if (!this.#closing) {
      const completion = Promise.withResolvers<readonly CloseOutcome[]>();
      const work = completion.promise.finally(() => {
        if (this.#closing === work) this.#closing = undefined;
      });
      this.#closing = work;
      this.#close().then(completion.resolve, completion.reject);
    }
    return observePromise(this.#closing, signal);
  }

  async #close(): Promise<readonly CloseOutcome[]> {
    this.#connection = "closed";
    this.#replacement?.retire();
    this.disconnect();
    const entries = [...this.#executions.values()];
    const unresolved = new Set(entries.filter((entry) => entry.admission.pending));
    const exits = entries.map((entry) => entry.lifetime.beginClose());
    await Promise.allSettled(entries.map((entry) => entry.admission.resolve(this.#channel)));
    const outcomes = await Promise.all(
      exits.map((exit, index) => {
        const entry = entries[index]!;
        return unresolved.has(entry) && !entry.admission.pending ? exit.wait() : exit.settled();
      }),
    );
    await this.flushProofs();
    return Object.freeze(outcomes);
  }

  async reload(reload: () => void, signal?: AbortSignal): Promise<void> {
    const outcomes = await this.close(signal);
    if (outcomes.some((outcome) => outcome.status !== "released") || !this.#outbox.empty)
      throw new RealmError("close_unconfirmed", "reload requires complete release and durable proof acknowledgement");
    reload();
  }
}
