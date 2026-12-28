import { FrameError } from "./errors.js";
import { observeCallback } from "./callback-observation.js";
import {
  DEFAULT_LIFETIME_WORK,
  DEFAULT_LIFETIME_RESOURCES,
  MAX_CLOSE_FAILURES,
  type ReleaseState,
} from "./author.generated.js";

export type Awaitable<T> = T | PromiseLike<T>;

export interface Failure {
  readonly phase: "task" | "cleanup";
  /** The label of the resource, or of the lifetime that ran the task. */
  readonly label: string;
  readonly detail: string;
}

export interface Release {
  readonly status: ReleaseState;
  readonly evidence?: string;
  readonly error?: unknown;
}

export interface CloseOutcome {
  readonly status: ReleaseState;
  readonly pending: readonly string[];
  readonly failures: readonly Failure[];
  readonly omittedFailures: number;
}

export function closeFailure(outcome: CloseOutcome): FrameError | undefined {
  const failures = outcome.failures.map(({ phase, label, detail }) => `; ${phase} of ${label} failed: ${detail}`);
  if (outcome.status === "unconfirmed") {
    return new FrameError(
      "close_unconfirmed",
      `the release of ${outcome.pending.join(", ")} is not confirmed${failures.join("")}`,
      { cause: outcome },
    );
  }
  if (failures.length > 0) {
    return new FrameError("close_failed", `everything is released, but not without errors${failures.join("")}`, {
      cause: outcome,
    });
  }
}

export interface LifetimeLimits {
  readonly tasks: number;
  /** Cleanups, acquired resources and branches. */
  readonly resources: number;
}

const DEFAULT_LIMITS: LifetimeLimits = Object.freeze({
  tasks: DEFAULT_LIFETIME_WORK,
  resources: DEFAULT_LIFETIME_RESOURCES,
});
const MAX_LIFETIME_TEXT_CODE_UNITS = 1024;
// V8 keeps the call sites of an Error alive, and an AbortSignal keeps its reason.
const CLOSED_REASON = Object.freeze(new FrameError("closed", "the lifetime is closing"));

function boundedLifetimeText(value: string, subject: string): string {
  if (typeof value !== "string" || !value.trim() || value.length > MAX_LIFETIME_TEXT_CODE_UNITS) {
    throw new TypeError(`${subject} must be a text of 1 to ${MAX_LIFETIME_TEXT_CODE_UNITS} characters`);
  }
  return value;
}

function describe(error: unknown): string {
  const text = error instanceof Error || typeof error === "string" ? String(error) : `a thrown ${typeof error}`;
  return text.slice(0, MAX_LIFETIME_TEXT_CODE_UNITS);
}

function abortReason(signal: AbortSignal): unknown {
  return signal.reason ?? new DOMException("the wait was cancelled", "AbortError");
}

export interface Exit {
  readonly outcome: CloseOutcome;
  settled(signal?: AbortSignal): Promise<CloseOutcome>;
  wait(signal?: AbortSignal): Promise<CloseOutcome>;
  subscribe(observer: ExitObserver): () => void;
}

type ExitObserver = (outcome: CloseOutcome) => unknown;

function ignoreExitObserverFailure(): void {}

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
      for (const unsubscribe of this.#members.values()) {
        unsubscribe();
      }
    }
    for (const observer of observers) {
      observeCallback(observer, outcome, ignoreExitObserverFailure);
    }
  }
}

const UNSETTLED: CloseOutcome = Object.freeze({
  status: "unconfirmed",
  pending: Object.freeze([]),
  failures: Object.freeze([]),
  omittedFailures: 0,
});

class ExitRecord {
  readonly view: Exit;
  #outcome = UNSETTLED;
  #progress: "sealed" | "draining" | "settled" = "sealed";
  readonly #observers = new ExitObservers();

  constructor() {
    const current = () => this.outcome;
    this.view = Object.freeze({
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
  get running(): boolean {
    return this.#progress !== "settled";
  }

  settled(signal?: AbortSignal): Promise<CloseOutcome> {
    return this.#waitFor(false, signal);
  }

  wait(signal?: AbortSignal): Promise<CloseOutcome> {
    return this.#waitFor(true, signal);
  }

  #waitFor(terminal: boolean, signal?: AbortSignal): Promise<CloseOutcome> {
    if (signal?.aborted) return Promise.reject(abortReason(signal));
    if (!this.running && (!terminal || this.#outcome.status === "released")) return Promise.resolve(this.#outcome);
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

  startDraining(): boolean {
    if (this.#progress === "draining" || this.#outcome.status === "released") return false;
    this.#progress = "draining";
    return true;
  }

  publish(outcome: CloseOutcome): void {
    this.#outcome = outcome;
    this.#progress = "settled";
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
    boundedLifetimeText(evidence, "the evidence of a release");
    if (this.#state.status === "released") return;
    if (this.#state.status === "pending") {
      throw new FrameError("invalid", `the cleanup of ${this.label} has not run, so its release cannot be confirmed`);
    }
    const { resume } = this.#state;
    this.#state = { status: "released" };
    resume();
  }
}

export interface Cleanup {
  /**
   * Confirms a release that the cleanup itself could not confirm. Throws before the
   * cleanup has run.
   */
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
  #parent?: Lifetime;
  #providers = new Set<Lifetime>();
  #dependents = new Set<Lifetime>();
  readonly #exitObservers = new ExitObservers();

  constructor(label: string, limits: LifetimeLimits = DEFAULT_LIMITS) {
    this.label = boundedLifetimeText(label, "the label of a lifetime");
    const captured = { tasks: limits.tasks, resources: limits.resources };
    for (const value of Object.values(captured)) {
      if (!Number.isSafeInteger(value) || value < 1) {
        throw new TypeError("the limits of a lifetime must be positive integers");
      }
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
    if (this.#exit) throw new FrameError("closed", `${this.label} is closed and accepts no more work`);
  }

  run<T>(task: (signal: AbortSignal) => Awaitable<T>): Promise<T> {
    return this.#startWork(task, (error) => this.#record("task", this.label, error));
  }

  /** Close waits for this work. Unlike run, a failure is not part of the close outcome. */
  withWork<T>(work: (signal: AbortSignal) => Awaitable<T>): Promise<T> {
    return this.#startWork(work);
  }

  #startWork<T>(work: (signal: AbortSignal) => Awaitable<T>, onFailure?: (error: unknown) => void): Promise<T> {
    this.assertOpen();
    if (this.#tasks.size >= this.#limits.tasks) {
      throw new FrameError("capacity", `${this.label} already runs ${this.#limits.tasks} tasks`);
    }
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

  #assertRoom(): void {
    this.assertOpen();
    if (this.#resources.length + this.#children.size >= this.#limits.resources) {
      throw new FrameError("capacity", `${this.label} already owns ${this.#limits.resources} resources`);
    }
  }

  cleanup(cleanup: () => Awaitable<void | Release>, label = "resource"): Cleanup {
    this.#assertRoom();
    if (typeof cleanup !== "function") throw new TypeError(`the cleanup of ${label} must be a function`);
    const resource = new OwnedResource(boundedLifetimeText(label, "the label of a resource"), cleanup, () =>
      this.#resume(),
    );
    this.#resources.push(resource);
    return resource.handle;
  }

  /** If create fails, it must have released what it created. */
  async acquire<T>(
    label: string,
    create: (signal: AbortSignal, cleanup: Cleanup) => Awaitable<T>,
    closeResource: (value: T) => Awaitable<void | Release>,
  ): Promise<Acquired<T>> {
    if (typeof create !== "function" || typeof closeResource !== "function") {
      throw new TypeError(`create and closeResource of ${label} must be functions`);
    }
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
      if (releaseFailure) {
        throw new AggregateError([result.reason, releaseFailure], `the work with ${label} and its release failed`);
      }
      throw result.reason;
    }
    if (releaseFailure) throw releaseFailure;
    return result.value;
  }

  branch(label: string): Lifetime {
    this.#assertRoom();
    const child = new Lifetime(label, this.#limits);
    this.#children.add(child);
    child.#parent = this;
    return child;
  }

  #childReleased(child: Lifetime, { failures, omittedFailures }: CloseOutcome): void {
    this.#children.delete(child);
    for (const item of failures) {
      if (this.#failures.length < MAX_CLOSE_FAILURES) {
        this.#failures.push(item);
      } else {
        this.#omittedFailures++;
      }
    }
    this.#omittedFailures += omittedFailures;
  }

  /** The provider cannot finish closing before this lifetime does. */
  dependsOn(provider: Lifetime): void {
    this.assertOpen();
    provider.assertOpen();
    const reachable = new Set<Lifetime>([this]);
    for (const current of reachable) {
      if (current === provider) {
        throw new FrameError("invalid", `${this.label} cannot depend on ${provider.label}, which depends on it`);
      }
      for (const child of current.#children) {
        reachable.add(child);
      }
      for (const dependent of current.#dependents) {
        reachable.add(dependent);
      }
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
      owner.#exit = new ExitRecord();
      sealed.push(owner);
      pending.push(...owner.#children);
    }
    for (const owner of sealed) {
      owner.#controller.abort(CLOSED_REASON);
    }
    for (const owner of sealed) {
      owner.#resume();
    }
    return this.#exit!.view;
  }

  close(signal?: AbortSignal): Promise<CloseOutcome> {
    return this.beginClose().settled(signal);
  }
  wait(signal?: AbortSignal): Promise<CloseOutcome> {
    return this.beginClose().wait(signal);
  }

  #record(phase: Failure["phase"], label: string, error: unknown): void {
    if (this.#failures.length < MAX_CLOSE_FAILURES) {
      this.#failures.push(Object.freeze({ phase, label, detail: describe(error) }));
    } else {
      this.#omittedFailures++;
    }
  }

  #resume(): void {
    const draining: Lifetime[] = [];
    const pending: Lifetime[] = [this];
    for (const owner of pending) {
      if (!owner.#exit?.startDraining()) continue;
      draining.push(owner);
      // They wait for this lifetime, so they have not settled either.
      if (owner.#parent) pending.push(owner.#parent);
      pending.push(...owner.#providers);
    }
    for (const owner of draining) {
      void owner.#drain();
    }
  }

  #stillClosing(): Lifetime[] {
    return [...this.#children, ...this.#dependents].filter((other) => other.#exit?.running);
  }

  async #drain(): Promise<void> {
    await Promise.allSettled(this.#tasks);
    for (let others = this.#stillClosing(); others.length > 0; others = this.#stillClosing()) {
      await Promise.all(others.map((other) => other.close()));
    }
    while (this.#children.size === 0 && this.#dependents.size === 0 && this.#resources.length) {
      const resource = this.#resources.at(-1)!;
      await resource.attempt((error) => this.#record("cleanup", resource.label, error));
      if (!resource.released) break;
      this.#resources.pop();
    }
    const pending = [...this.#children].map((child) => `child:${child.label}`);
    pending.push(...[...this.#dependents].map((dependent) => `dependent:${dependent.label}`));
    pending.push(...this.#resources.map((resource) => resource.label));
    const outcome: CloseOutcome = Object.freeze({
      status: pending.length ? "unconfirmed" : "released",
      pending: Object.freeze(pending),
      failures: Object.freeze([...this.#failures]),
      omittedFailures: this.#omittedFailures,
    });
    this.#exit!.publish(outcome);
    this.#exitObservers.publish(outcome);
    if (outcome.status === "released") {
      this.#tasks.clear();
      this.#resources = [];
      this.#children.clear();
      this.#failures = [];
      for (const provider of this.#providers) {
        provider.#dependents.delete(this);
      }
      this.#providers.clear();
      if (this.#parent) this.#parent.#childReleased(this, outcome);
      this.#parent = undefined;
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
      if (lifetime.closing) throw new FrameError("closed", `${lifetime.label} closed before its resource was ready`);
    } catch (error) {
      const releaseFailure = closeFailure(await lifetime.close());
      if (releaseFailure) {
        throw new AggregateError([error, releaseFailure], `the creation and the release of ${lifetime.label} failed`);
      }
      throw error;
    }
    return Object.freeze(acquired);
  }

  readonly with = <R>(work: (value: T, signal: AbortSignal) => Awaitable<R>): Promise<R> => {
    const state = this.#state;
    if (state.status === "released" || !state.value) throw new FrameError("closed", "the acquired value is closed");
    const value = state.value.value;
    return state.lifetime.withWork((signal) => work(value, signal));
  };

  readonly close = (signal?: AbortSignal): Promise<CloseOutcome> => this.#exit().settled(signal);

  readonly wait = (signal?: AbortSignal): Promise<CloseOutcome> => this.#exit().wait(signal);

  #exit(): Exit {
    return this.#state.status === "released" ? this.#state.exit : this.#state.lifetime.beginClose();
  }
}
