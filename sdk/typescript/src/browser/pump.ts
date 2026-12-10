import { FrameError } from "../index.js";
import { observeCallback } from "../callback-observation.js";
import { Runtime } from "./runtime.js";

export interface PumpOptions {
  readonly preparationCapacity: number;
  onError(error: unknown): unknown;
}

const RETRY_BASE_MILLISECONDS = 100;
const RETRY_LIMIT_MILLISECONDS = 10_000;

/** Pending plans stay at the Host until their original execution settles. */
export class ControlPump {
  readonly #runtime: Runtime;
  readonly #preparationCapacity: number;
  readonly #onError: PumpOptions["onError"];
  readonly #stopping = new AbortController();
  readonly #preparations = new Map<string, Promise<void>>();
  // Plans left at the Host for lack of capacity do not advance its projection,
  // so a released slot must end the held poll and read them again.
  #deferred = false;
  #woken = false;
  #waiting?: AbortController;
  #polling?: Promise<void>;
  #proofs?: Promise<void>;
  #running?: Promise<void>;
  #closing?: Promise<void>;
  #failure?: { error: unknown };

  constructor(runtime: Runtime, options: PumpOptions) {
    const { preparationCapacity, onError } = options;
    if (!Number.isSafeInteger(preparationCapacity) || preparationCapacity < 1)
      throw new TypeError("preparation capacity must be a positive safe integer");
    if (typeof onError !== "function") throw new TypeError("control pump error handler must be a function");
    this.#runtime = runtime;
    this.#preparationCapacity = preparationCapacity;
    this.#onError = onError.bind(options);
  }

  synchronize(): Promise<void> {
    return this.#poll(false);
  }

  #poll(wait: boolean): Promise<void> {
    if (this.#stopping.signal.aborted) return Promise.reject(new FrameError("closed", "control pump is closed"));
    if (this.#polling) return this.#polling;
    const completion = Promise.withResolvers<void>();
    this.#polling = completion.promise.finally(() => {
      this.#polling = undefined;
    });
    this.#flushProofs();
    this.#synchronize(wait).then(completion.resolve, completion.reject);
    return this.#polling;
  }

  async #synchronize(wait: boolean): Promise<void> {
    if (this.#stopping.signal.aborted) return;
    const waiting = wait ? new AbortController() : undefined;
    this.#waiting = waiting;
    try {
      await this.#runtime.poll(
        (plans) => {
          if (this.#stopping.signal.aborted) return;
          this.#deferred = false;
          for (const plan of plans) {
            if (this.#preparations.has(plan.execution.id)) continue;
            if (this.#preparations.size >= this.#preparationCapacity) {
              this.#deferred = true;
              break;
            }
            const preparation = this.#runtime
              .prepare(plan)
              .then(
                () => {},
                (error) => this.#report(error),
              )
              .finally(() => {
                this.#preparations.delete(plan.execution.id);
                if (this.#deferred) this.#wake();
                this.#flushProofs();
              });
            this.#preparations.set(plan.execution.id, preparation);
          }
        },
        wait,
        waiting ? AbortSignal.any([this.#stopping.signal, waiting.signal]) : this.#stopping.signal,
      );
    } finally {
      if (this.#waiting === waiting) this.#waiting = undefined;
    }
    this.#flushProofs();
  }

  #wake(): void {
    this.#woken = true;
    this.#waiting?.abort();
  }

  #flushProofs(): void {
    if (
      this.#stopping.signal.aborted ||
      this.#runtime.connection === "paused" ||
      this.#runtime.pendingProofs.length === 0
    )
      return;
    const work = this.#runtime.flushProofs();
    if (this.#proofs === work) return;
    this.#proofs = work;
    const settled = () => {
      if (this.#proofs === work) this.#proofs = undefined;
    };
    void work.then(settled, (error) => {
      settled();
      this.#report(error);
    });
  }

  #report(error: unknown): void {
    if (this.#stopping.signal.aborted) return;
    observeCallback(this.#onError, error, (error) => {
      this.#failure ??= { error };
      this.#stopping.abort(error);
    });
  }

  run(signal?: AbortSignal): Promise<void> {
    if (this.#running) return Promise.reject(new FrameError("invalid_plan", "control pump is already running"));
    if (this.#stopping.signal.aborted) return Promise.reject(new FrameError("closed", "control pump is closed"));
    const completion = Promise.withResolvers<void>();
    this.#running = completion.promise;
    this.#run(signal).then(completion.resolve, completion.reject);
    return this.#running;
  }

  async #run(signal?: AbortSignal): Promise<void> {
    let closing: Promise<void> | undefined;
    const observeClose = () => {
      closing ??= this.#closing;
    };
    const stop = () => {
      // The finally block joins this same close, including its rejection.
      closing ??= this.close();
      void closing.catch(() => {});
    };
    signal?.addEventListener("abort", stop, { once: true });
    this.#stopping.signal.addEventListener("abort", observeClose, { once: true });
    this.#runtime.observeProofs(() => this.#flushProofs(), this.#stopping.signal);
    if (signal?.aborted) stop();
    try {
      let failures = 0;
      while (!this.#stopping.signal.aborted && this.#runtime.connection !== "closed") {
        const wait = !this.#woken;
        this.#woken = false;
        try {
          await this.#poll(wait);
          failures = 0;
        } catch (error) {
          this.#report(error);
          // Nothing announces that the Host is reachable again.
          await delay(
            Math.min(RETRY_BASE_MILLISECONDS * 2 ** failures, RETRY_LIMIT_MILLISECONDS),
            this.#stopping.signal,
          );
          failures++;
        }
      }
    } finally {
      signal?.removeEventListener("abort", stop);
      this.#stopping.signal.removeEventListener("abort", observeClose);
      await (closing ?? this.close());
    }
  }

  close(): Promise<void> {
    if (this.#closing) return this.#closing;
    const completion = Promise.withResolvers<void>();
    this.#closing = completion.promise.catch((error) => {
      this.#closing = undefined;
      throw error;
    });
    this.#stopping.abort();
    this.#close().then(completion.resolve, completion.reject);
    return this.#closing;
  }

  async #close(): Promise<void> {
    const [resources, ...work] = await Promise.allSettled([
      this.#runtime.close(),
      this.#polling,
      this.#proofs,
      ...this.#preparations.values(),
    ]);
    const failures: unknown[] = [];
    if (this.#failure) failures.push(this.#failure.error);
    for (const result of [resources, ...work]) if (result.status === "rejected") failures.push(result.reason);
    if (resources.status === "fulfilled" && resources.value.some((outcome) => outcome.status !== "released"))
      failures.push(new FrameError("close_unconfirmed", "original runtime resources have not released"));
    if (failures.length) throw new AggregateError(failures, "control pump shutdown did not complete");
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
