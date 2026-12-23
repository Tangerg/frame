import type { ContractRef } from "@frame/sdk";
import { RealmError } from "../error.js";
import type { RealmSession, Use } from "../index.js";
import type { AcquireRequest, Execution, Snapshot } from "../../protocol.generated.js";

export interface Query<T> {
  readonly points: readonly ContractRef[];
  select(snapshot: Snapshot): AcquireRequest["selections"];
  call(use: Use): Promise<T>;
}

/** A task stays bound to the Host only by an acquisition of unknown outcome or by its open Use. */
export class QueryTask<T> {
  readonly #operationId = crypto.randomUUID();
  readonly #execution: Execution;
  readonly #query: Query<T>;
  #session?: RealmSession;
  #request?: AcquireRequest;
  #acquiring?: Promise<Use>;
  #use?: Use;
  #result?: Promise<T>;
  #closing = false;
  #closeWork?: Promise<void>;
  #onSettled?: () => void;

  constructor(session: RealmSession, execution: Execution, query: Query<T>, onSettled: () => void) {
    this.#session = session;
    this.#execution = Object.freeze({ ...execution });
    this.#query = query;
    this.#onSettled = onSettled;
  }

  get operationId(): string {
    return this.#operationId;
  }

  run(): Promise<T> {
    if (this.#closing) return Promise.reject(new RealmError("closed", "query task is closing"));
    if (this.#result) return this.#result;
    return this.#acquire().then((use) => {
      if (this.#closing) throw new RealmError("closed", "query task is closing");
      this.#result ??= this.#query.call(use);
      return this.#result;
    });
  }

  close(): Promise<void> {
    this.#closing = true;
    this.#closeWork ??= this.#release().catch((error) => {
      this.#closeWork = undefined;
      throw error;
    });
    return this.#closeWork;
  }

  #acquire(): Promise<Use> {
    if (this.#use) return Promise.resolve(this.#use);
    this.#acquiring ??= this.#dispatch(this.#session!).finally(() => {
      this.#acquiring = undefined;
    });
    return this.#acquiring;
  }

  async #dispatch(session: RealmSession): Promise<Use> {
    try {
      this.#request ??= await this.#choose(session);
      const use = await session.acquire(this.#request);
      this.#use = use;
      use.lifetime.observeExit((outcome) => {
        if (outcome.status === "released" && !this.#closing) this.#forget();
      });
      return use;
    } catch (error) {
      if (!session.hasPendingAcquisition(this.#operationId)) this.#forget();
      throw error;
    }
  }

  async #choose(session: RealmSession): Promise<AcquireRequest> {
    const snapshot = await session.snapshot(this.#query.points);
    if (this.#closing) throw new RealmError("closed", "query task is closing");
    return Object.freeze({
      operationId: this.#operationId,
      execution: this.#execution,
      reads: snapshot.reads,
      selections: this.#query.select(snapshot),
    });
  }

  async #release(): Promise<void> {
    const session = this.#session;
    if (!session) return;
    try {
      await this.#acquiring;
    } catch {
      // Closing resolves the same admission below; run already reports its error.
    }
    if (!this.#use && session.hasPendingAcquisition(this.#operationId)) {
      try {
        await this.#acquire();
      } catch (error) {
        if (session.hasPendingAcquisition(this.#operationId)) throw error;
      }
    }
    if (this.#use) {
      const outcome = await this.#use.close();
      if (outcome.status !== "released")
        throw new RealmError("close_unconfirmed", "query use has not released", { cause: outcome });
      await session.flushProofs();
    }
    this.#forget();
  }

  #forget(): void {
    this.#closing = true;
    this.#request = undefined;
    this.#use = undefined;
    this.#result = undefined;
    this.#session = undefined;
    const onSettled = this.#onSettled;
    this.#onSettled = undefined;
    onSettled?.();
  }
}
