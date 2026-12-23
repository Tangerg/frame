import { FrameError, type Lifetime } from "@frame/sdk";
import type { ExitScope } from "../protocol.generated.js";
import type { ControlChannel } from "./control.js";

/** The exits that a Runtime owes its Host, each from the start of its scope to the acknowledged proof. */
export class ProofOutbox {
  readonly recorded = new EventTarget();
  readonly #capacity: number;
  readonly #running = new Set<ExitScope>();
  // Proofs leave in the order of the exits: a Use exits before the scope that owns it.
  readonly #pending = new Map<ExitScope, () => void>();
  #delivery?: Promise<void>;

  constructor(capacity: number) {
    if (!Number.isSafeInteger(capacity) || capacity < 1)
      throw new TypeError("proof capacity must be a positive safe integer");
    this.#capacity = capacity;
  }

  /** Opens a lifetime whose release is the proof. Settled runs once the Host has acknowledged it. */
  owe(scope: ExitScope, open: () => Lifetime, settled: () => void): Lifetime {
    // Not a refusal by the Host, which may already hold the scope.
    if (this.#running.size + this.#pending.size >= this.#capacity)
      throw new FrameError("capacity", "unacknowledged proof capacity reached");
    const lifetime = open();
    this.#running.add(scope);
    lifetime.observeExit((outcome) => {
      if (outcome.status !== "released") return;
      this.#running.delete(scope);
      this.#pending.set(scope, settled);
      this.recorded.dispatchEvent(new Event("recorded"));
    });
    return lifetime;
  }

  get pending(): readonly ExitScope[] {
    return Object.freeze([...this.#pending.keys()]);
  }
  get empty(): boolean {
    return this.#running.size + this.#pending.size === 0;
  }

  /** Joins the delivery in progress, which also takes the proofs recorded while it lasts. */
  flush(channel: () => ControlChannel): Promise<void> {
    if (this.#delivery) return this.#delivery;
    const { promise, resolve } = Promise.withResolvers<void>();
    this.#delivery = promise;
    resolve(this.#deliver(channel));
    return promise;
  }

  async #deliver(channel: () => ControlChannel): Promise<void> {
    try {
      for (const [scope, settled] of this.#pending) {
        await this.#prove(scope, channel);
        this.#pending.delete(scope);
        settled();
      }
    } finally {
      // Cleared in the turn of the last check, so that a later proof never joins a delivery that has ended.
      this.#delivery = undefined;
    }
  }

  async #prove(scope: ExitScope, channel: () => ControlChannel): Promise<void> {
    for (;;) {
      const current = channel();
      try {
        return await current.request("prove", scope);
      } catch (error) {
        // The channel that replaced this one states the exit again.
        if (!current.retired) throw error;
      }
    }
  }
}
