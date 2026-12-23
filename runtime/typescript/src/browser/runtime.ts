import { RealmError } from "./error.js";
import { captureProtocol } from "../protocol-capture.js";
import { Lifetime, sameContract, type Awaitable, type Contribution, type Event, type Point } from "@frame/sdk";
import type {
  AcquiredUse,
  AcquireRequest,
  ExitScope,
  LocalPlan,
  Poll,
  RealmID,
  RouteGrant,
} from "../protocol.generated.js";
import { retryable } from "../retryable.js";
import { ControlChannel, type ConnectionState, type HostControl } from "./control.js";
import { BrowserExecution, type UnitAdapters } from "./execution.js";
import { RealmObjects } from "./objects.js";
import { ProofOutbox } from "./outbox.js";
import { openPublication, type Publication } from "./publication.js";
import { eventRoute, type EventRoute } from "./route.js";
import { RealmScope } from "./scope.js";
import { BrowserUse, type Use } from "./use.js";

export interface RuntimeOptions extends UnitAdapters {
  readonly control: HostControl;
  readonly proofCapacity: number;
}

/**
 * Runs what one Host approved for one Realm. An execution or Use stays here from
 * its first admission request until the Host has acknowledged its exit.
 */
export class Runtime {
  /** Settles once everything is released and the Host has acknowledged every exit. */
  readonly close = retryable(() => this.#close());
  readonly #adapters: UnitAdapters;
  readonly #outbox: ProofOutbox;
  readonly #objects = new RealmObjects();
  readonly #executions = new Map<string, BrowserExecution>();
  readonly #uses = new Map<string, BrowserUse>();
  // The first projection names the Realm, which every later channel has to serve.
  #realm?: RealmID;
  #channel: ControlChannel;
  // The latest channel to replace the current one, until it has read the Realm.
  #replacement?: ControlChannel;
  #connection: ConnectionState = "connected";

  constructor(options: RuntimeOptions) {
    this.#adapters = options;
    this.#outbox = new ProofOutbox(options.proofCapacity);
    this.#channel = new ControlChannel(options.control);
  }

  get channel(): ControlChannel {
    return this.#channel;
  }
  get connection(): ConnectionState {
    return this.#connection;
  }
  get pendingProofs(): readonly ExitScope[] {
    return this.#outbox.pending;
  }

  observeProofs(recorded: () => void, signal: AbortSignal): void {
    this.#outbox.recorded.addEventListener("recorded", recorded, { signal });
  }

  assertConnected(): void {
    if (this.#connection !== "connected")
      throw new RealmError("unavailable", "runtime accepts no new framework work on this control channel");
  }

  /** Prepares a plan that the Host listed. Repeating it asks again what the Host has yet to answer. */
  async prepare(plan: LocalPlan): Promise<void> {
    const { executionId } = plan;
    let execution = this.#executions.get(executionId);
    if (!execution) {
      const scope = this.#hold(
        { executionId },
        () => new Lifetime(`execution:${executionId}`),
        () => this.#executions.delete(executionId),
      );
      execution = new BrowserExecution(plan, scope, this.#adapters, this.#objects);
      this.#executions.set(executionId, execution);
    }
    await execution.prepare(() => this.#channel);
  }

  #hold(name: ExitScope, open: () => Lifetime, settled: () => void): RealmScope {
    Object.freeze(name);
    return new RealmScope(name, this.#outbox.owe(name, open, settled));
  }

  #scope({ executionId, useId }: ExitScope): RealmScope | undefined {
    return (useId === undefined ? this.#executions.get(executionId) : this.#uses.get(useId))?.scope;
  }

  #openScope(name: ExitScope): RealmScope {
    const scope = this.#scope(name);
    if (!scope || scope.lifetime.closing)
      throw new RealmError("stale_binding", "this Runtime no longer runs the named scope");
    return scope;
  }

  /** Asks the Host for a Use of what the application selected. */
  async acquire(request: AcquireRequest): Promise<Use> {
    const { lifetime } = this.#openScope(request.owner);
    const { control } = this.#channel;
    return this.acquireFrom((signal) => control.request("acquire", request, signal), lifetime.signal);
  }

  /** Takes its turn in this Realm's acquisitions for a Use that the application's own endpoint selects. */
  async acquireFrom(select: (signal: AbortSignal) => Promise<AcquiredUse>, owner?: AbortSignal): Promise<Use> {
    this.assertConnected();
    return this.accept(await this.#channel.acquire(select, owner));
  }

  /** Opens a Use that the Host acquired for this Runtime. Accepting it again returns the same Use. */
  async accept(received: AcquiredUse): Promise<Use> {
    this.assertConnected();
    const acquired = captureProtocol("AcquiredUse", received);
    const { id, owner } = acquired;
    let use = this.#uses.get(id);
    if (!use) {
      const { lifetime } = this.#openScope(owner);
      const scope = this.#hold(
        { executionId: owner.executionId, useId: id },
        () => lifetime.branch(`use:${id}`),
        () => this.#uses.delete(id),
      );
      use = new BrowserUse(acquired, scope);
      this.#uses.set(id, use);
    }
    return use.open(this.#channel, this.#objects, () => this.assertConnected());
  }

  /** Opens the Use that carries a native event and delivers to the listener within it. */
  async route<T>(
    received: RouteGrant,
    event: Event<T>,
    listener: (payload: T, signal: AbortSignal) => Awaitable<void>,
  ): Promise<EventRoute<T>> {
    const { contract, use } = captureProtocol("RouteGrant", received);
    if (!sameContract(event.ref, contract))
      throw new RealmError("contract_mismatch", "the approved route carries another event");
    return eventRoute(await this.accept(use), listener, () => this.assertConnected());
  }

  /** Provides one more member of a Point that the execution's Unit declares. The caller publishes it. */
  publication<M, V>(
    executionId: string,
    point: Point<M, V>,
    name: string,
    contribution: Contribution<M, V>,
  ): Publication {
    return openPublication(this.#openScope({ executionId }), point, name, contribution, this.#objects, this);
  }

  disconnect(): void {
    this.#replaceChannel(new ControlChannel(this.#channel.control));
  }

  /** Aborted observations can reenter, so the next channel takes charge before they end. */
  #replaceChannel(channel: ControlChannel): void {
    const retired = this.#channel;
    this.#channel = channel;
    if (this.#connection === "connected") this.#connection = "paused";
    retired.retire();
  }

  /**
   * Resolves with the control it replaced, once the new one has read this Realm
   * and takes charge. Until then, and after a failure, the current one keeps
   * serving. A later call supersedes this one.
   */
  async reconnect(control: HostControl): Promise<HostControl> {
    const channel = new ControlChannel(control);
    const superseded = this.#replacement;
    this.#replacement = channel;
    superseded?.retire();
    let projection: Poll;
    try {
      projection = await this.#read(channel);
    } catch (cause) {
      if (!channel.retired) throw cause;
      throw new RealmError("unavailable", "control replacement was superseded", { cause });
    } finally {
      if (this.#replacement === channel) this.#replacement = undefined;
    }
    const replaced = this.#channel.control;
    this.#replaceChannel(channel);
    this.#apply(channel, projection);
    return replaced;
  }

  async #read(channel: ControlChannel, after?: string, owner?: AbortSignal): Promise<Poll> {
    const projection = await channel.request("poll", after === undefined ? {} : { after }, owner);
    channel.assertLive();
    this.#realm ??= projection.realm;
    if (projection.realm !== this.#realm)
      throw new RealmError("permission_denied", "control channel belongs to another realm");
    return projection;
  }

  /** Leaves this Runtime connected only once it reflects what its Host has ended. */
  #apply(channel: ControlChannel, { sealed, fences }: Poll): void {
    if (sealed && this.#connection !== "closed") this.#connection = "cleanupOnly";
    for (const fence of fences) this.#scope(fence)?.lifetime.beginClose();
    if (sealed) for (const { scope } of this.#executions.values()) scope.lifetime.beginClose();
    // Closing work can reenter and replace this channel again.
    if (this.#connection === "paused" && this.#channel === channel) this.#connection = "connected";
  }

  /**
   * Returns the plans that are left to prepare. A waiting poll is held by the
   * Host until its projection gains work that this channel has not returned.
   */
  async poll(wait = false, owner?: AbortSignal): Promise<readonly LocalPlan[]> {
    if (this.#connection === "closed") return [];
    const channel = this.#channel;
    try {
      const projection = await this.#read(channel, wait ? channel.projection : undefined, owner);
      channel.projection = projection.revision;
      this.#apply(channel, projection);
      return this.#unprepared(projection.plans);
    } catch (error) {
      // Its replacement owns admission now, so this channel can neither schedule nor pause it.
      if (owner?.aborted || channel.retired) return [];
      this.disconnect();
      throw error;
    }
  }

  // The Host lists an execution that ended here until it learns the exit. It no
  // longer lists one that it withdrew, whose admission still has to be answered.
  #unprepared(listed: readonly LocalPlan[]): readonly LocalPlan[] {
    const plans = new Map(listed.map((plan) => [plan.executionId, plan]));
    for (const [executionId, { plan, scope }] of this.#executions) {
      if (scope.lifetime.closing) plans.delete(executionId);
      else if (scope.unanswered) plans.set(executionId, plan);
    }
    return [...plans.values()];
  }

  flushProofs(): Promise<void> {
    return this.#outbox.flush(() => this.#channel);
  }

  async #close(): Promise<void> {
    this.#connection = "closed";
    this.#replacement?.retire();
    this.disconnect();
    const exits = [...this.#executions.values()].map(({ scope }) => scope.lifetime.beginClose());
    const outcomes = await Promise.all(exits.map((exit) => exit.settled()));
    await this.flushProofs();
    if (!this.#outbox.empty)
      throw new RealmError("close_unconfirmed", "original resources have not released", { cause: outcomes });
  }
}
