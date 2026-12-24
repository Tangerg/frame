import { type Awaitable } from "../index.js";
import { ProcessError } from "./peer.js";
import { wire } from "./profile.generated.js";

const finished = "the call is finished and takes no more chunks";

export class StreamCall {
  readonly #stop = new AbortController();
  readonly signal: AbortSignal;
  #closed = false;
  #pending?: Promise<void>;
  #failure?: ProcessError;

  constructor(parent: AbortSignal) {
    this.signal = AbortSignal.any([parent, this.#stop.signal]);
  }

  #fail(cause: unknown): ProcessError {
    this.#failure ??= ProcessError.afterDispatch(cause);
    this.#stop.abort(this.#failure);
    return this.#failure;
  }

  deliver(wait: AbortSignal, consume: (signal: AbortSignal) => Awaitable<void>): Promise<void> {
    let delivery: Promise<void>;
    if (this.#closed) {
      delivery = Promise.reject(new ProcessError(wire.errors.closed, finished));
    } else if (this.#pending) {
      delivery = Promise.reject(this.#fail(new Error("a chunk was sent before the previous one was delivered")));
    } else {
      const active = AbortSignal.any([this.signal, wait]);
      delivery = Promise.resolve()
        .then(async () => {
          try {
            active.throwIfAborted();
            await consume(active);
            active.throwIfAborted();
          } catch (cause) {
            throw this.#fail(cause);
          }
        })
        .finally(() => {
          this.#pending = undefined;
        });
      this.#pending = delivery;
    }
    void delivery.catch(() => {});
    return delivery;
  }

  async run<T>(invoke: (signal: AbortSignal) => Promise<T>): Promise<T> {
    let response: { status: "returned"; value: T } | { status: "failed"; cause: unknown };
    try {
      response = { status: "returned", value: await invoke(this.signal) };
    } catch (cause) {
      response = { status: "failed", cause };
    }
    this.#closed = true;
    const pending = this.#pending;
    if (response.status === "failed") this.#stop.abort(response.cause);
    if (pending) {
      this.#fail(
        new Error(
          "the call ended before its last chunk was delivered",
          response.status === "failed" ? { cause: response.cause } : undefined,
        ),
      );
      await pending.catch(() => {});
    }
    if (this.#failure) throw this.#failure;
    if (response.status === "failed") throw response.cause;
    this.#stop.abort(new ProcessError(wire.errors.closed, finished));
    return response.value;
  }
}
