import { RealmError } from "./error.js";
import { captureProtocol } from "../protocol-capture.js";
import { Lifetime, sameContract, type Awaitable, type Contribution, type Event, type Point } from "@frame/sdk";
import type {
  AcquiredUse,
  AcquireRequest,
  CommandID,
  ExitScope,
  LocalPlan,
  Poll,
  RealmID,
  RouteGrant,
} from "../protocol.generated.js";
import { retryable } from "../retryable.js";
import { Commands } from "./command.js";
import { ControlChannel, type ConnectionState, type HostControl } from "./control.js";
import { BrowserExecution, type UnitAdapters } from "./execution.js";
import { RealmObjects } from "./objects.js";
import { Outbox } from "./outbox.js";
import { openPublication, type Publication } from "./publication.js";
import { openRoute, type EventRoute } from "./route.js";
import { RealmScope } from "./scope.js";
import { openUse, type Use } from "./use.js";

export interface RuntimeOptions extends UnitAdapters {
  readonly control: HostControl;
  readonly proofCapacity: number;
}

/**
 * Runs what one Host approved for one Realm. An execution or Use stays here from
 * its first admission request until the Host has acknowledged its exit.
 */
export class Runtime {
  /** Settles once everything is released and the Host has acknowledged all that this Runtime owed it. */
  readonly close = retryable(() => this.#close());
  readonly #adapters: UnitAdapters;
  readonly #outbox: Outbox;
  readonly #commands = new Commands();
  readonly #objects = new RealmObjects();
  readonly #executions = new Map<string, BrowserExecution>();
  readonly #uses = new Map<string, RealmScope>();
  // An acquisition may end in a statement, which a closing Runtime has to wait for.
  readonly #acquisitions = new Lifetime("realm acquisitions");
  // The first projection names the Realm, which every later channel has to serve.
  #realm?: RealmID;
  #channel: ControlChannel;
  // The latest channel to replace the current one, until it has read the Realm.
  #replacement?: ControlChannel;
  #connection: ConnectionState = "connected";

  constructor(options: RuntimeOptions) {
    this.#adapters = options;
    this.#outbox = new Outbox(options.proofCapacity);
    this.#channel = new ControlChannel(options.control);
  }

  get channel(): ControlChannel {
    return this.#channel;
  }
  get connection(): ConnectionState {
    return this.#connection;
  }
  get pendingProofs(): readonly ExitScope[] {
    return this.#outbox.proofs;
  }

  observeOutbox(recorded: () => void, signal: AbortSignal): void {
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
    return useId === undefined ? this.#executions.get(executionId)?.scope : this.#uses.get(useId);
  }

  #servingScope(name: ExitScope): RealmScope {
    const scope = this.#scope(name);
    if (!scope?.serves) throw new RealmError("stale_binding", "this Runtime does not run the named scope");
    return scope;
  }

  /** Asks the Host for a Use of what the application selected. */
  async acquire(request: Omit<AcquireRequest, "command">): Promise<Use> {
    const { lifetime } = this.#servingScope(request.owner);
    const { control } = this.#channel;
    return this.acquireFrom(
      (command, signal) => control.request("acquire", { ...request, command }, signal),
      lifetime.signal,
    );
  }

  /**
   * Takes its turn in this Realm's acquisitions for a Use that the application's own
   * endpoint acquires under the given command. Either the caller gets the Use, or
   * this Runtime has the Host end whatever the command created or still might.
   */
  async acquireFrom(
    select: (command: CommandID, signal: AbortSignal) => Promise<AcquiredUse>,
    owner?: AbortSignal,
  ): Promise<Use> {
    this.assertConnected();
    return this.#acquisitions.withWork(async () => {
      const { scope, objects } = await this.#receive(select, owner);
      try {
        await scope.admit(this.#channel);
        return openUse(scope, objects, this.#objects, () => this.assertConnected());
      } catch (error) {
        scope.lifetime.beginClose();
        throw error;
      }
    });
  }

  /** Once this Runtime holds the Use, its exit speaks for it. Until then only the command can. */
  async #receive(
    select: (command: CommandID, signal: AbortSignal) => Promise<AcquiredUse>,
    abort?: AbortSignal,
  ): Promise<{ scope: RealmScope; objects: readonly string[] }> {
    const command = this.#commands.take();
    try {
      const received = await this.#channel.acquire((signal) => select(command, signal), abort);
      const { id, owner, objects } = captureProtocol("AcquiredUse", received);
      const { lifetime } = this.#servingScope(owner);
      const scope = this.#hold(
        { executionId: owner.executionId, useId: id },
        () => lifetime.branch(`use:${id}`),
        () => this.#uses.delete(id),
      );
      this.#uses.set(id, scope);
      this.#commands.release(command);
      return { scope, objects };
    } catch (error) {
      this.#outbox.withdraw(command, () => this.#commands.release(command));
      throw error;
    }
  }

  /** Delivers a native event to the listener within the Use that carries it. */
  route<T>(
    grant: RouteGrant,
    event: Event<T>,
    listener: (payload: T, signal: AbortSignal) => Awaitable<void>,
  ): EventRoute<T> {
    const { contract, use } = captureProtocol("RouteGrant", grant);
    if (!sameContract(event.ref, contract))
      throw new RealmError("contract_mismatch", "the approved route carries another event");
    return openRoute(this.#servingScope(use).lifetime, listener, () => this.assertConnected());
  }

  /** Provides one more member of a Point that the execution's Unit declares. The caller publishes it. */
  publication<M, V>(
    executionId: string,
    point: Point<M, V>,
    name: string,
    contribution: Contribution<M, V>,
  ): Publication {
    const execution = this.#servingScope({ executionId });
    return openPublication(execution, point, name, contribution, this.#objects, this.#commands, this);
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
    const acquisitions = this.#acquisitions.close();
    const exits = [...this.#executions.values()].map(({ scope }) => scope.lifetime.beginClose());
    await acquisitions;
    const outcomes = await Promise.all(exits.map((exit) => exit.settled()));
    await this.flushProofs();
    if (!this.#outbox.empty)
      throw new RealmError("close_unconfirmed", "original resources have not released", { cause: outcomes });
  }
}
