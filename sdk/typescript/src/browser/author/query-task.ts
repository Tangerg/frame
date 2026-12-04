import { FrameError } from "../../index.js";
import {
  isControlRefusal,
  type HostControl,
  type Runtime,
  type Use,
} from "../index.js";
import type {
  AcquireRequest,
  Execution,
  Snapshot,
  SnapshotRequest,
} from "../../protocol.generated.js";

export interface Query<T> {
  readonly points: readonly string[];
  select(snapshot: Snapshot): AcquireRequest["selections"];
  call(use: Use): Promise<T>;
}

export class QueryTask<T> {
  readonly #operationId = crypto.randomUUID();
  readonly #capture: SnapshotRequest;
  readonly #execution: Execution;
  readonly #query: Query<T>;
  #runtime?: Runtime;
  #control?: HostControl;
  #request?: AcquireRequest;
  #captureDispatched = false;
  #acquiring?: Promise<Use>;
  #use?: Use;
  #result?: Promise<T>;
  #closing = false;
  #closeWork?: Promise<void>;
  #onSettled?: () => void;

  constructor(
    runtime: Runtime,
    control: HostControl,
    execution: Execution,
    query: Query<T>,
    onSettled: () => void,
  ) {
    this.#runtime = runtime;
    this.#control = control;
    this.#execution = Object.freeze({ ...execution });
    this.#query = query;
    this.#capture = Object.freeze({
      operationId: crypto.randomUUID(),
      points: Object.freeze([...query.points]),
    });
    this.#onSettled = onSettled;
  }

  get operationId(): string {
    return this.#operationId;
  }

  run(): Promise<T> {
    if (this.#closing)
      return Promise.reject(new FrameError("closed", "query task is closing"));
    if (this.#result) return this.#result;
    return this.#acquire().then((use) => {
      if (this.#closing)
        throw new FrameError("closed", "query task is closing");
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
    if (this.#acquiring) return this.#acquiring;
    this.#acquiring = Promise.resolve()
      .then(async () => {
        if (!this.#request) {
          if (this.#closing)
            throw new FrameError("closed", "query task is closing");
          const previouslyDispatched = this.#captureDispatched;
          this.#captureDispatched = true;
          let snapshot: Snapshot;
          try {
            snapshot = await this.#control!.snapshot(this.#capture);
          } catch (error) {
            if (!previouslyDispatched && isControlRefusal(error))
              this.#forget();
            throw error;
          }
          if (this.#closing)
            throw new FrameError("closed", "query task is closing");
          try {
            this.#request = Object.freeze({
              operationId: this.operationId,
              snapshotId: snapshot.id,
              execution: this.#execution,
              selections: this.#query.select(snapshot),
            });
          } catch (error) {
            this.#closing = true;
            try {
              await this.#control!.closeSnapshot(this.#capture.operationId);
            } catch (closeFailure) {
              throw new AggregateError(
                [error, closeFailure],
                "snapshot selection and cleanup failed",
              );
            }
            this.#forget();
            throw error;
          }
        }
        const use = await this.#runtime!.acquire(this.#request);
        this.#use = use;
        use.lifetime.observeExit((outcome) => {
          if (outcome.status === "released" && !this.#closing) this.#forget();
        });
        return use;
      })
      .finally(() => {
        this.#acquiring = undefined;
      });
    return this.#acquiring;
  }

  async #release(): Promise<void> {
    const control = this.#control;
    const runtime = this.#runtime;
    if (!control || !runtime) return;
    if (!this.#use && this.#captureDispatched)
      await control.closeSnapshot(this.#capture.operationId);
    try {
      await this.#acquiring;
    } catch {
      // Closing resolves the same admission below; run already reports its error.
    }
    if (
      !this.#use &&
      this.#request &&
      runtime.hasPendingAcquisition(this.operationId)
    ) {
      try {
        await this.#acquire();
      } catch (error) {
        if (runtime.hasPendingAcquisition(this.operationId)) throw error;
      }
    }
    if (this.#use) {
      const outcome = await this.#use.close();
      if (outcome.status !== "released")
        throw new FrameError(
          "close_unconfirmed",
          "query use has not released",
          { cause: outcome },
        );
      await runtime.flushProofs();
    }
    this.#forget();
  }

  #forget(): void {
    this.#closing = true;
    this.#request = undefined;
    this.#use = undefined;
    this.#result = undefined;
    this.#control = undefined;
    this.#runtime = undefined;
    const onSettled = this.#onSettled;
    this.#onSettled = undefined;
    onSettled?.();
  }
}
