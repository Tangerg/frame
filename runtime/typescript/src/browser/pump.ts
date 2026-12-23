import { observeCallback } from "@frame/sdk";
import type { LocalPlan } from "../protocol.generated.js";
import type { Runtime } from "./runtime.js";

export interface PumpOptions {
  readonly preparationCapacity: number;
  onError(error: unknown): unknown;
}

const RETRY_BASE_MILLISECONDS = 100;
const RETRY_LIMIT_MILLISECONDS = 10_000;

export class ControlPump {
  readonly #runtime: Runtime;
  readonly #options: PumpOptions;
  readonly #stopping = new AbortController();
  readonly #preparing = new Set<string>();
  #deferred = false;
  #waking = new AbortController();
  #delivery?: Promise<void>;

  constructor(runtime: Runtime, options: PumpOptions) {
    const { preparationCapacity } = options;
    if (!Number.isSafeInteger(preparationCapacity) || preparationCapacity < 1)
      throw new TypeError("preparation capacity must be a positive safe integer");
    this.#runtime = runtime;
    this.#options = options;
    runtime.observeOutbox(() => this.#flushProofs(), this.#stopping.signal);
  }

  async run(): Promise<void> {
    let failures = 0;
    while (!this.#stopping.signal.aborted) {
      const woken = this.#waking.signal.aborted;
      if (woken) this.#waking = new AbortController();
      try {
        await this.synchronize(!woken);
        failures = 0;
      } catch (error) {
        this.#report(error);
        await delay(Math.min(RETRY_BASE_MILLISECONDS * 2 ** failures++, RETRY_LIMIT_MILLISECONDS), this.#idle);
      }
    }
  }

  async synchronize(wait = false): Promise<void> {
    const plans = await this.#runtime.poll(wait, wait ? this.#idle : this.#stopping.signal);
    if (this.#stopping.signal.aborted) return;
    this.#deferred = false;
    for (const plan of plans) {
      if (this.#preparing.has(plan.executionId)) continue;
      if (this.#preparing.size >= this.#options.preparationCapacity) {
        this.#deferred = true;
        break;
      }
      void this.#prepare(plan);
    }
    this.#flushProofs();
  }

  async #prepare(plan: LocalPlan): Promise<void> {
    this.#preparing.add(plan.executionId);
    try {
      await this.#runtime.prepare(plan);
    } catch (error) {
      this.#report(error);
    }
    this.#preparing.delete(plan.executionId);
    if (this.#deferred) this.wake();
  }

  get #idle(): AbortSignal {
    return AbortSignal.any([this.#stopping.signal, this.#waking.signal]);
  }

  wake(): void {
    this.#waking.abort();
  }

  #flushProofs(): void {
    if (this.#stopping.signal.aborted || this.#runtime.connection === "paused") return;
    const delivery = this.#runtime.flushProofs();
    if (delivery === this.#delivery) return;
    this.#delivery = delivery;
    delivery.catch((error) => this.#report(error));
  }

  #report(error: unknown): void {
    if (this.#stopping.signal.aborted) return;
    observeCallback(
      (error: unknown) => this.#options.onError(error),
      error,
      (failure) => globalThis.reportError?.(failure),
    );
  }

  close(): Promise<void> {
    this.#stopping.abort();
    return this.#runtime.close();
  }
}

function delay(milliseconds: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    if (signal.aborted) {
      resolve();
      return;
    }
    const complete = () => {
      clearTimeout(timer);
      signal.removeEventListener("abort", complete);
      resolve();
    };
    const timer = setTimeout(complete, milliseconds);
    signal.addEventListener("abort", complete, { once: true });
  });
}
