import { FrameError, type Lifetime } from "@frame/sdk";
import type { CommandID, ExitScope } from "../protocol.generated.js";
import type { ControlChannel } from "./control.js";
import { onRelease } from "./scope.js";

type Statement =
  { readonly method: "prove"; readonly input: ExitScope } | { readonly method: "withdraw"; readonly input: CommandID };

export class Outbox {
  readonly recorded = new EventTarget();
  readonly #capacity: number;
  readonly #running = new Set<ExitScope>();
  readonly #pending = new Map<Statement, () => void>();
  #delivery?: Promise<void>;

  constructor(capacity: number) {
    if (!Number.isSafeInteger(capacity) || capacity < 1)
      throw new TypeError("proof capacity must be a positive safe integer");
    this.#capacity = capacity;
  }

  owe(scope: ExitScope, open: () => Lifetime, settled: () => void): Lifetime {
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

  withdraw(command: CommandID, settled: () => void): void {
    this.#record({ method: "withdraw", input: command }, settled);
  }

  #record(statement: Statement, settled: () => void): void {
    this.#pending.set(statement, settled);
    this.recorded.dispatchEvent(new Event("recorded"));
  }

  get proofs(): readonly ExitScope[] {
    const proofs: ExitScope[] = [];
    for (const { method, input } of this.#pending.keys()) if (method === "prove") proofs.push(input);
    return Object.freeze(proofs);
  }
  get empty(): boolean {
    return this.#running.size + this.#pending.size === 0;
  }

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
      this.#delivery = undefined;
    }
  }

  async #state({ method, input }: Statement, channel: () => ControlChannel): Promise<void> {
    for (;;) {
      const current = channel();
      try {
        return await current.request(method, input);
      } catch (error) {
        if (!current.retired) throw error;
      }
    }
  }
}
