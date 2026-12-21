import { FrameError, type ErrorCode } from "./errors.js";
import { observeCallback } from "./callback-observation.js";
import {
  DEFAULT_LIFETIME_WORK,
  DEFAULT_LIFETIME_RESOURCES,
  MAX_CLOSE_FAILURES,
  type ReleaseState,
} from "./author.generated.js";

export type Awaitable<T> = T | PromiseLike<T>;

export interface Failure {
  readonly phase: "task" | "cleanup" | "child";
  readonly category: ErrorCode | "exception" | "thrown_value";
}

export interface Release {
  readonly status: ReleaseState;
  readonly evidence?: string;
  readonly error?: unknown;
}

export interface CloseOutcome {
  readonly closeId: string;
  readonly status: ReleaseState;
  readonly pending: readonly string[];
  readonly failures: readonly Failure[];
  readonly omittedFailures: number;
}

export function closeFailure(outcome: CloseOutcome): FrameError | undefined {
  if (outcome.status === "unconfirmed")
    return new FrameError("close_unconfirmed", "resource release is unconfirmed", { cause: outcome });
  if (outcome.failures.length > 0 || outcome.omittedFailures > 0)
    return new FrameError("close_failed", "lifetime close reported failures", { cause: outcome });
}

export interface LifetimeLimits {
  readonly tasks: number;
  readonly resources: number;
  readonly children: number;
}

const DEFAULT_LIMITS: LifetimeLimits = Object.freeze({
  tasks: DEFAULT_LIFETIME_WORK,
  resources: DEFAULT_LIFETIME_RESOURCES,
  children: 256,
});
const maximumLifetimeTextCodeUnits = 1024;
// An AbortSignal keeps its reason after release. A fresh Error at Close would
// also keep engine-specific call sites and their receivers alive indefinitely.
const CLOSED_REASON = Object.freeze(new FrameError("closed", "lifetime is closing"));

function boundedLifetimeText(value: string, label: string): string {
  if (typeof value !== "string" || !value.trim() || value.length > maximumLifetimeTextCodeUnits)
    throw new TypeError(`${label} must be a nonempty bounded string`);
  return value;
}

function failure(phase: Failure["phase"], error: unknown): Failure {
  // Long-lived reports never retain thrown values, messages, or plugin closures.
  return Object.freeze({ phase, category: failureCategory(error) });
}

function failureCategory(error: unknown): Failure["category"] {
  if (error instanceof FrameError) return error.code;
  return error instanceof Error ? "exception" : "thrown_value";
}

function abortReason(signal: AbortSignal): unknown {
  return signal.reason ?? new DOMException("waiting cancelled", "AbortError");
}

export interface Exit {
  readonly id: string;
  readonly outcome: CloseOutcome;
  settled(signal?: AbortSignal): Promise<CloseOutcome>;
  wait(signal?: AbortSignal): Promise<CloseOutcome>;
  subscribe(observer: ExitObserver): () => void;
}

type ExitObserver = (outcome: CloseOutcome) => unknown;

function ignoreExitObserverFailure(): void {
  // Observation cannot delay or alter the original resource's release evidence.
}

// Owner observers and detached exit observers have separate lifetimes.
// A retained unsubscribe must lose both references with its membership.
class ExitObservers {
  readonly #members = new Map<ExitObserver, () => void>();

  subscribe(observer: ExitObserver): () => void {
    const existing = this.#members.get(observer);
    if (existing) return existing;
    let active: { source: ExitObservers; observer: ExitObserver } | undefined = { source: this, observer };
    const unsubscribe = () => {
      if (!active) return;
      active.source.#members.delete(active.observer);
      active = undefined;
    };
    this.#members.set(observer, unsubscribe);
    return unsubscribe;
  }

  publish(outcome: CloseOutcome): void {
    const observers = [...this.#members.keys()];
    if (outcome.status === "released") {
      for (const unsubscribe of this.#members.values()) unsubscribe();
    }
    for (const observer of observers) observeCallback(observer, outcome, ignoreExitObserverFailure);
  }
}

/** An exit observation has no reference back to the resource owner. */
class ExitRecord {
  readonly view: Exit;
  readonly id: string;
  #outcome: CloseOutcome;
  #published = false;
  readonly #observers = new ExitObservers();

  constructor(id: string) {
    this.id = boundedLifetimeText(id, "close identity");
    this.#outcome = Object.freeze({
      closeId: id,
      status: "unconfirmed",
      pending: Object.freeze([]),
      failures: Object.freeze([]),
      omittedFailures: 0,
    });
    const current = () => this.outcome;
    this.view = Object.freeze({
      id: this.id,
      get outcome() {
        return current();
      },
      settled: (signal?: AbortSignal) => this.settled(signal),
      wait: (signal?: AbortSignal) => this.wait(signal),
      subscribe: (observer: ExitObserver) => this.subscribe(observer),
    });
  }

  get outcome(): CloseOutcome {
    return this.#outcome;
  }

  settled(signal?: AbortSignal): Promise<CloseOutcome> {
    return this.#waitFor(false, signal);
  }

  wait(signal?: AbortSignal): Promise<CloseOutcome> {
    return this.#waitFor(true, signal);
  }

  #waitFor(terminal: boolean, signal?: AbortSignal): Promise<CloseOutcome> {
    if (signal?.aborted) return Promise.reject(abortReason(signal));
    if (this.#published && (!terminal || this.#outcome.status === "released")) return Promise.resolve(this.#outcome);
    return new Promise((resolve, reject) => {
      const abort = () => {
        unsubscribe();
        reject(abortReason(signal!));
      };
      const unsubscribe = this.subscribe((outcome) => {
        if (terminal && outcome.status !== "released") return;
        unsubscribe();
        signal?.removeEventListener("abort", abort);
        resolve(outcome);
      });
      signal?.addEventListener("abort", abort, { once: true });
    });
  }

  subscribe(observer: ExitObserver): () => void {
    if (this.#outcome.status === "released") return () => {};
    return this.#observers.subscribe(observer);
  }

  /** @internal Only the original Lifetime advances its exit observation. */
  publish(outcome: CloseOutcome): void {
    if (this.#outcome.status === "released") return;
    this.#outcome = outcome;
    this.#published = true;
    this.#observers.publish(outcome);
  }
}

type CleanupState =
  | { status: "pending"; cleanup: () => Awaitable<void | Release>; resume: () => void }
  | { status: "awaitingProof"; resume: () => void }
  | { status: "released" };

class OwnedResource {
  readonly label: string;
  readonly handle: Cleanup = Object.freeze({ confirmReleased: (evidence: string) => this.#confirm(evidence) });
  #state: CleanupState;

  constructor(label: string, cleanup: () => Awaitable<void | Release>, resume: () => void) {
    this.label = label;
    this.#state = { status: "pending", cleanup, resume };
  }

  get released(): boolean {
    return this.#state.status === "released";
  }

  /** Runs cleanup at most once; a failure is recorded, never thrown. */
  async attempt(record: (error: unknown) => void): Promise<void> {
    if (this.#state.status !== "pending") return;
    const { cleanup, resume } = this.#state;
    this.#state = { status: "awaitingProof", resume };
    try {
      const result = await cleanup();
      if (result?.error !== undefined) record(result.error);
      if (result === undefined || result.status === "released") this.#state = { status: "released" };
    } catch (error) {
      record(error);
    }
  }

  #confirm(evidence: string): void {
    boundedLifetimeText(evidence, "release evidence");
    if (this.#state.status === "released") return;
    if (this.#state.status === "pending") throw new FrameError("invalid", "resource exit has not started");
    const { resume } = this.#state;
    this.#state = { status: "released" };
    resume();
  }
}

export interface Cleanup {
  /** Only the adapter that owns the actual resource can supply this evidence. */
  confirmReleased(evidence: string): void;
}

export interface Acquired<T> {
  with<R>(work: (value: T, signal: AbortSignal) => Awaitable<R>): Promise<R>;
  close(signal?: AbortSignal): Promise<CloseOutcome>;
  wait(signal?: AbortSignal): Promise<CloseOutcome>;
}

export class Lifetime {
  readonly label: string;
  readonly #controller = new AbortController();
  readonly #limits: LifetimeLimits;
  #tasks = new Set<Promise<unknown>>();
  #resources: OwnedResource[] = [];
  #children = new Set<Lifetime>();
  #failures: Failure[] = [];
  #omittedFailures = 0;
  #exit?: ExitRecord;
  #draining = false;
  #parentRelease?: (outcome: CloseOutcome) => void;
  #providers = new Set<Lifetime>();
  #dependents = new Set<Lifetime>();
  readonly #exitObservers = new ExitObservers();

  constructor(label: string, limits: LifetimeLimits = DEFAULT_LIMITS) {
    this.label = boundedLifetimeText(label, "lifetime label");
    const captured = { tasks: limits.tasks, resources: limits.resources, children: limits.children };
    for (const value of Object.values(captured)) {
      if (!Number.isSafeInteger(value) || value < 1)
        throw new TypeError("lifetime limits must be positive safe integers");
    }
    this.#limits = Object.freeze(captured);
  }

  get signal(): AbortSignal {
    return this.#controller.signal;
  }
  get closing(): boolean {
    return this.#exit !== undefined;
  }
  get exit(): Exit | undefined {
    return this.#exit?.view;
  }

  observeExit(observer: ExitObserver): () => void {
    if (this.#exit) observeCallback(observer, this.#exit.outcome, ignoreExitObserverFailure);
    if (this.#exit?.outcome.status === "released") return () => {};
    return this.#exitObservers.subscribe(observer);
  }

  assertOpen(): void {
    if (this.#exit) throw new FrameError("closed", "lifetime no longer accepts work");
  }

  run<T>(task: (signal: AbortSignal) => Awaitable<T>): Promise<T> {
    return this.#startWork(task, (error) => this.#record("task", error));
  }

  // The caller owns the result. Close must join the work without reporting it again.
  withWork<T>(work: (signal: AbortSignal) => Awaitable<T>): Promise<T> {
    return this.#startWork(work);
  }

  #startWork<T>(work: (signal: AbortSignal) => Awaitable<T>, onFailure?: (error: unknown) => void): Promise<T> {
    this.assertOpen();
    if (this.#tasks.size >= this.#limits.tasks) throw new FrameError("capacity", "lifetime task capacity reached");
    // Register before invoking user code: reentrant Close must see this work.
    const { promise: owned, resolve, reject } = Promise.withResolvers<T>();
    this.#tasks.add(owned);
    owned.then(
      () => {
        this.#tasks.delete(owned);
      },
      (error: unknown) => {
        this.#tasks.delete(owned);
        onFailure?.(error);
      },
    );
    try {
      resolve(work(this.signal));
    } catch (error) {
      reject(error);
    }
    return owned;
  }

  cleanup(cleanup: () => Awaitable<void | Release>, label = "resource"): Cleanup {
    this.assertOpen();
    if (this.#resources.length >= this.#limits.resources)
      throw new FrameError("capacity", "lifetime resource capacity reached");
    if (typeof cleanup !== "function") throw new TypeError("cleanup must be a function");
    const resource = new OwnedResource(boundedLifetimeText(label, "resource label"), cleanup, () => this.#resume());
    this.#resources.push(resource);
    return resource.handle;
  }

  // The creator transfers ownership only on success; it owns rollback on failure.
  async acquire<T>(
    label: string,
    create: (signal: AbortSignal, cleanup: Cleanup) => Awaitable<T>,
    closeResource: (value: T) => Awaitable<void | Release>,
  ): Promise<Acquired<T>> {
    if (typeof create !== "function" || typeof closeResource !== "function")
      throw new TypeError("resource creation and release must be functions");
    return AcquiredValue.create(this.branch(label), create, closeResource);
  }

  async withResource<T, R>(
    label: string,
    create: (signal: AbortSignal, cleanup: Cleanup) => Awaitable<T>,
    closeResource: (value: T) => Awaitable<void | Release>,
    work: (value: T, signal: AbortSignal) => Awaitable<R>,
  ): Promise<R> {
    const acquired = await this.acquire(label, create, closeResource);
    let result: PromiseSettledResult<R>;
    try {
      result = { status: "fulfilled", value: await acquired.with(work) };
    } catch (reason) {
      result = { status: "rejected", reason };
    }
    const releaseFailure = closeFailure(await acquired.close());
    if (result.status === "rejected") {
      if (releaseFailure)
        throw new AggregateError([result.reason, releaseFailure], "operation and resource close failed");
      throw result.reason;
    }
    if (releaseFailure) throw releaseFailure;
    return result.value;
  }

  branch(label: string): Lifetime {
    this.assertOpen();
    if (this.#children.size >= this.#limits.children)
      throw new FrameError("capacity", "lifetime child capacity reached");
    const child = new Lifetime(label, this.#limits);
    this.#children.add(child);
    child.#parentRelease = (outcome) => {
      this.#children.delete(child);
      for (const item of outcome.failures) {
        if (this.#failures.length < MAX_CLOSE_FAILURES) this.#failures.push(item);
        else this.#omittedFailures++;
      }
      this.#omittedFailures += outcome.omittedFailures;
      this.#resume();
    };
    return child;
  }

  /** Records an already approved resource edge; it does not resolve a provider. */
  dependsOn(provider: Lifetime): void {
    this.assertOpen();
    provider.assertOpen();
    // Parent exit joins its children just as provider exit joins its consumers.
    // Admission must consider both edges before introducing another wait.
    const reachable = new Set<Lifetime>([this]);
    for (const current of reachable) {
      if (current === provider) throw new FrameError("invalid", "resource dependency cycle");
      for (const child of current.#children) reachable.add(child);
      for (const dependent of current.#dependents) reachable.add(dependent);
    }
    this.#providers.add(provider);
    provider.#dependents.add(this);
  }

  beginClose(): Exit {
    if (this.#exit) return this.#exit.view;
    const sealed: Lifetime[] = [];
    const pending: Lifetime[] = [this];
    for (let index = 0; index < pending.length; index++) {
      const owner = pending[index]!;
      if (owner.#exit) continue;
      owner.#exit = new ExitRecord(crypto.randomUUID());
      sealed.push(owner);
      pending.push(...owner.#children);
    }
    // Abort handlers can reenter siblings. Seal every admission before invoking
    // any handler; the original owners still join their actual work afterward.
    for (const owner of sealed) owner.#controller.abort(CLOSED_REASON);
    for (const owner of sealed) owner.#resume();
    return this.#exit!.view;
  }

  close(signal?: AbortSignal): Promise<CloseOutcome> {
    return this.beginClose().settled(signal);
  }
  wait(signal?: AbortSignal): Promise<CloseOutcome> {
    return this.beginClose().wait(signal);
  }

  #record(phase: Failure["phase"], error: unknown): void {
    if (this.#failures.length < MAX_CLOSE_FAILURES) this.#failures.push(failure(phase, error));
    else this.#omittedFailures++;
  }

  #resume(): void {
    if (!this.#exit || this.#exit.outcome.status === "released" || this.#draining) return;
    this.#draining = true;
    void this.#drain();
  }

  async #drain(): Promise<void> {
    await Promise.allSettled(this.#tasks);
    await Promise.all([...this.#children].map((child) => child.close()));
    await Promise.all(
      [...this.#dependents].filter((dependent) => dependent.closing).map((dependent) => dependent.close()),
    );
    // Admission is sealed. Recheck the graph after each await, then publish
    // without yielding so a proof cannot fall between the check and settlement.
    while (this.#children.size === 0 && this.#dependents.size === 0 && this.#resources.length) {
      const resource = this.#resources.at(-1)!;
      await resource.attempt((error) => this.#record("cleanup", error));
      if (!resource.released) break;
      this.#resources.pop();
    }
    const pending = [...this.#children].map((child) => `child:${child.label}`);
    pending.push(...[...this.#dependents].map((dependent) => `dependent:${dependent.label}`));
    pending.push(...this.#resources.map((resource) => resource.label));
    const outcome: CloseOutcome = Object.freeze({
      closeId: this.#exit!.id,
      status: pending.length ? "unconfirmed" : "released",
      pending: Object.freeze(pending),
      failures: Object.freeze([...this.#failures]),
      omittedFailures: this.#omittedFailures,
    });
    this.#draining = false;
    this.#exit!.publish(outcome);
    this.#exitObservers.publish(outcome);
    if (outcome.status === "released") {
      this.#tasks.clear();
      this.#resources = [];
      this.#children.clear();
      this.#failures = [];
      for (const provider of this.#providers) {
        provider.#dependents.delete(this);
        provider.#resume();
      }
      this.#providers.clear();
      const releaseParent = this.#parentRelease;
      this.#parentRelease = undefined;
      releaseParent?.(outcome);
    }
  }
}

type OwnedValue<T> = { readonly status: "owned"; readonly lifetime: Lifetime; value?: { readonly value: T } };

class AcquiredValue<T> implements Acquired<T> {
  #state: OwnedValue<T> | { readonly status: "released"; readonly exit: Exit };

  private constructor(owned: OwnedValue<T>) {
    this.#state = owned;
    owned.lifetime.observeExit((outcome) => {
      if (outcome.status === "released") this.#state = { status: "released", exit: owned.lifetime.exit! };
    });
  }

  static async create<T>(
    lifetime: Lifetime,
    create: (signal: AbortSignal, cleanup: Cleanup) => Awaitable<T>,
    release: (value: T) => Awaitable<void | Release>,
  ): Promise<Acquired<T>> {
    const owned: OwnedValue<T> = { status: "owned", lifetime };
    const acquired = new AcquiredValue(owned);
    const cleanup = lifetime.cleanup(() => (owned.value ? release(owned.value.value) : undefined), lifetime.label);
    try {
      await lifetime.withWork(async (signal) => {
        owned.value = { value: await create(signal, cleanup) };
      });
      if (lifetime.closing) throw new FrameError("closed", "resource arrived after its use closed");
    } catch (error) {
      const releaseFailure = closeFailure(await lifetime.close());
      if (releaseFailure) throw new AggregateError([error, releaseFailure], "resource acquisition and close failed");
      throw error;
    }
    return Object.freeze(acquired);
  }

  readonly with = <R>(work: (value: T, signal: AbortSignal) => Awaitable<R>): Promise<R> => {
    const state = this.#state;
    if (state.status === "released" || !state.value) throw new FrameError("closed", "acquired value is closed");
    const value = state.value.value;
    return state.lifetime.withWork((signal) => work(value, signal));
  };

  readonly close = (signal?: AbortSignal): Promise<CloseOutcome> => this.#exit().settled(signal);

  readonly wait = (signal?: AbortSignal): Promise<CloseOutcome> => this.#exit().wait(signal);

  #exit(): Exit {
    return this.#state.status === "released" ? this.#state.exit : this.#state.lifetime.beginClose();
  }
}
