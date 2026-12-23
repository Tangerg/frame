import { FrameError, type Lifetime } from "@frame/sdk";
import type { CommandID, ExitScope } from "../protocol.generated.js";
import type { ControlChannel } from "./control.js";
import { onRelease } from "./scope.js";

/** What only a Runtime can tell its Host: a scope has exited, or nothing will come of a command. */
type Statement =
  { readonly method: "prove"; readonly input: ExitScope } | { readonly method: "withdraw"; readonly input: CommandID };

/** The statements that a Runtime owes its Host, each until it is acknowledged. */
export class Outbox {
  readonly recorded = new EventTarget();
  readonly #capacity: number;
  // Every scope will have to state its exit, so it takes its place from the start.
  readonly #running = new Set<ExitScope>();
  // Statements leave in the order in which they became true: a Use exits before the scope that owns it.
  readonly #pending = new Map<Statement, () => void>();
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
    onRelease(lifetime, () => {
      this.#running.delete(scope);
      this.#record({ method: "prove", input: scope }, settled);
    });
    return lifetime;
  }

  /** Gives up what a command creates. Settled runs once the Host holds nothing of it and never will. */
  withdraw(command: CommandID, settled: () => void): void {
    this.#record({ method: "withdraw", input: command }, settled);
  }

  #record(statement: Statement, settled: () => void): void {
    this.#pending.set(statement, settled);
    this.recorded.dispatchEvent(new Event("recorded"));
  }

  /** The exits that the Host has yet to acknowledge. */
  get proofs(): readonly ExitScope[] {
    const proofs: ExitScope[] = [];
    for (const { method, input } of this.#pending.keys()) if (method === "prove") proofs.push(input);
    return Object.freeze(proofs);
  }
  get empty(): boolean {
    return this.#running.size + this.#pending.size === 0;
  }

  /** Joins the delivery in progress, which also takes the statements recorded while it lasts. */
  flush(channel: () => ControlChannel): Promise<void> {
    if (this.#delivery) return this.#delivery;
    const { promise, resolve } = Promise.withResolvers<void>();
    this.#delivery = promise;
    resolve(this.#deliver(channel));
    return promise;
  }

  async #deliver(channel: () => ControlChannel): Promise<void> {
    try {
      for (const [statement, settled] of this.#pending) {
        await this.#state(statement, channel);
        this.#pending.delete(statement);
        settled();
      }
    } finally {
      // Cleared in the turn of the last check, so that a later statement never joins a delivery that has ended.
      this.#delivery = undefined;
    }
  }

  async #state({ method, input }: Statement, channel: () => ControlChannel): Promise<void> {
    for (;;) {
      const current = channel();
      try {
        return await current.request(method, input);
      } catch (error) {
        // The channel that replaced this one states it again.
        if (!current.retired) throw error;
      }
    }
  }
}
