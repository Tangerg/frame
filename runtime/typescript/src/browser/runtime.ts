import { contractText, RealmError, unreleased } from "./error.js";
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
import { onRelease, RealmScope } from "./scope.js";
import { openUse, type Use } from "./use.js";

export interface RuntimeOptions extends UnitAdapters {
  readonly control: HostControl;
}

export class Runtime {
  readonly close = retryable(() => this.#close());
  readonly #adapters: UnitAdapters;
  readonly #outbox = new Outbox();
  readonly #commands = new Commands();
  readonly #objects = new RealmObjects();
  readonly #executions = new Map<string, BrowserExecution>();
  readonly #uses = new Map<string, RealmScope>();
  readonly #acquisitions = new Lifetime("the Realm");
  #realm?: RealmID;
  #channel: ControlChannel;
  #replacement?: ControlChannel;
  #connection: ConnectionState = "connected";

  constructor(options: RuntimeOptions) {
    this.#adapters = options;
    this.#channel = new ControlChannel(options.control);
  }

  get channel(): ControlChannel {
    return this.#channel;
  }
  get connection(): ConnectionState {
    return this.#connection;
  }

  observeOutbox(recorded: () => void, signal: AbortSignal): void {
    this.#outbox.recorded.addEventListener("recorded", recorded, { signal });
  }

  assertConnected(): void {
    if (this.#connection !== "connected") {
      throw new RealmError("unavailable", `the page takes no new work, because its connection is ${this.#connection}`);
    }
  }

  async prepare(plan: LocalPlan): Promise<void> {
    const { executionId } = plan;
    let execution = this.#executions.get(executionId);
    if (!execution) {
      const scope = this.#hold({ executionId }, new Lifetime(`execution ${executionId}`), () =>
        this.#executions.delete(executionId),
      );
      execution = new BrowserExecution(plan, scope, this.#adapters, this.#objects);
      this.#executions.set(executionId, execution);
    }
    await execution.prepare(() => this.#channel);
  }

  #hold(name: ExitScope, lifetime: Lifetime, settled: () => void): RealmScope {
    onRelease(lifetime, () => this.#outbox.record({ method: "prove", input: name }, settled));
    return new RealmScope(Object.freeze(name), lifetime);
  }

  #scope({ executionId, useId }: ExitScope): RealmScope | undefined {
    return useId === undefined ? this.#executions.get(executionId)?.scope : this.#uses.get(useId);
  }

  #servingScope(name: ExitScope): RealmScope {
    const scope = this.#scope(name);
    if (!scope?.serves) {
      const { executionId, useId } = name;
      const subject = useId === undefined ? `execution ${executionId}` : `Use ${useId}`;
      throw new RealmError("stale_binding", `${subject} does not run in this page`);
    }
    return scope;
  }

  async acquire(request: Omit<AcquireRequest, "command">): Promise<Use> {
    const { lifetime } = this.#servingScope(request.owner);
    const { control } = this.#channel;
    return this.acquireFrom(
      (command, signal) => control.request("acquire", { ...request, command }, signal),
      lifetime.signal,
    );
  }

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
        // The caller may flush as soon as it knows of the failure.
        await scope.lifetime.close();
        throw error;
      }
    });
  }

  async #receive(
    select: (command: CommandID, signal: AbortSignal) => Promise<AcquiredUse>,
    abort?: AbortSignal,
  ): Promise<{ scope: RealmScope; objects: readonly string[] }> {
    const command = this.#commands.take();
    try {
      const received = await this.#channel.acquire((signal) => select(command, signal), abort);
      const { id, owner, objects } = captureProtocol("AcquiredUse", received);
      const { lifetime } = this.#servingScope(owner);
      const name = { executionId: owner.executionId, useId: id };
      const scope = this.#hold(name, lifetime.branch(`Use ${id}`), () => this.#uses.delete(id));
      this.#uses.set(id, scope);
      this.#commands.release(command);
      return { scope, objects };
    } catch (error) {
      this.#outbox.record({ method: "withdraw", input: command }, () => this.#commands.release(command));
      throw error;
    }
  }

  route<T>(
    grant: RouteGrant,
    event: Event<T>,
    listener: (payload: T, signal: AbortSignal) => Awaitable<void>,
  ): EventRoute<T> {
    const { contract, use } = captureProtocol("RouteGrant", grant);
    if (!sameContract(event.ref, contract)) {
      throw new RealmError(
        "contract_mismatch",
        `the route carries ${contractText(contract)}, a different event than ${contractText(event.ref)}`,
      );
    }
    return openRoute(this.#servingScope(use).lifetime, listener, () => this.assertConnected());
  }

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

  #replaceChannel(channel: ControlChannel): void {
    const retired = this.#channel;
    this.#channel = channel;
    if (this.#connection === "connected") this.#connection = "paused";
    retired.retire();
  }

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
      throw new RealmError("unavailable", "a later reconnect replaced this one", { cause });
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
    if (projection.realm !== this.#realm) {
      throw new RealmError("permission_denied", "the credential belongs to another Realm");
    }
    return projection;
  }

  #apply(channel: ControlChannel, { sealed, fences }: Poll): void {
    if (sealed && this.#connection !== "closed") this.#connection = "cleanupOnly";
    for (const fence of fences) {
      this.#scope(fence)?.lifetime.beginClose();
    }
    if (sealed) {
      for (const { scope } of this.#executions.values()) {
        scope.lifetime.beginClose();
      }
    }
    if (this.#connection === "paused" && this.#channel === channel) this.#connection = "connected";
  }

  async poll(wait = false, owner?: AbortSignal): Promise<readonly LocalPlan[]> {
    if (this.#connection === "closed") return [];
    const channel = this.#channel;
    try {
      const projection = await this.#read(channel, wait ? channel.revision : undefined, owner);
      channel.revision = projection.revision;
      this.#apply(channel, projection);
      return this.#unprepared(projection.plans);
    } catch (error) {
      if (owner?.aborted || channel.retired) return [];
      this.disconnect();
      throw error;
    }
  }

  #unprepared(listed: readonly LocalPlan[]): readonly LocalPlan[] {
    const plans = new Map(listed.map((plan) => [plan.executionId, plan]));
    for (const [executionId, { plan, scope }] of this.#executions) {
      if (scope.lifetime.closing) {
        plans.delete(executionId);
      } else if (scope.unanswered) {
        plans.set(executionId, plan);
      }
    }
    return [...plans.values()];
  }

  flush(): Promise<void> {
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
    await this.flush();
    if (this.#executions.size) throw unreleased(outcomes);
  }
}
