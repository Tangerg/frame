import type { ContractRef } from "@frame/sdk";
import type { AcquireRequest, ExitScope, Snapshot } from "../../protocol.generated.js";
import { retryable } from "../../retryable.js";
import { RealmError } from "../error.js";
import type { RealmSession, Use } from "../index.js";

export interface Query<T> {
  readonly points: readonly ContractRef[];
  select(snapshot: Snapshot): AcquireRequest["selections"];
  call(use: Use): Promise<T>;
}

export class QueryTask<T> {
  /** Rejects while the Use is not released. A later call tries again. */
  readonly close = retryable(() => this.#close());
  readonly #session: RealmSession;
  readonly #owner: ExitScope;
  readonly #query: Query<T>;
  #use?: Use;
  #call?: Promise<T>;
  #closing = false;

  constructor(session: RealmSession, owner: ExitScope, query: Query<T>) {
    this.#session = session;
    this.#owner = owner;
    this.#query = query;
  }

  /**
   * Repeated calls return the first result. Only a failure to acquire the Use lets a
   * later call try again.
   */
  run(): Promise<T> {
    if (this.#closing) return Promise.reject(new RealmError("closed", "query task is closing"));
    this.#call ??= this.#start();
    return this.#call;
  }

  async #start(): Promise<T> {
    try {
      this.#use = await this.#acquire();
      this.#assertOpen();
    } catch (error) {
      this.#call = undefined;
      throw error;
    }
    return this.#query.call(this.#use);
  }

  async #acquire(): Promise<Use> {
    const snapshot = await this.#session.snapshot(this.#query.points);
    this.#assertOpen();
    const selections = this.#query.select(snapshot);
    return this.#session.acquire({ owner: this.#owner, reads: snapshot.reads, selections });
  }

  #assertOpen(): void {
    if (this.#closing) throw new RealmError("closed", "query task is closing");
  }

  async #close(): Promise<void> {
    this.#closing = true;
    if (!this.#use) await this.#call?.catch(() => {});
    if (!this.#use) return;
    const outcome = await this.#use.close();
    if (outcome.status !== "released")
      throw new RealmError("close_unconfirmed", "query use has not released", { cause: outcome });
    await this.#session.flushProofs();
  }
}
