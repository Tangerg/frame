import { RealmError } from "./error.js";
import type { ControlInputs, ControlOutputs } from "../protocol.generated.js";
import { CONTROL_REFUSAL_CODES } from "../protocol.generated.js";
import { observePromise } from "../promise-observation.js";

/**
 * A Runtime's relation to its Host: connected admits new work, paused awaits the
 * next projection, cleanupOnly may only settle existing work, closed admits none.
 */
export type ConnectionState = "connected" | "paused" | "cleanupOnly" | "closed";

/**
 * The authenticated transport to the single Go Host owns reply admission: a
 * resolved value is a decoded, frozen protocol message, and a malformed reply
 * rejects as outcome_unknown for a mutation or unavailable for an observation.
 */
export type HostControl = {
  [K in keyof ControlInputs]: ControlInputs[K] extends Record<string, never>
    ? (signal?: AbortSignal) => Promise<ControlOutputs[K]>
    : (input: ControlInputs[K], signal?: AbortSignal) => Promise<ControlOutputs[K]>;
};

// Request signals can outlive their channel; their reason must not retain its stack receivers.
const RETIRED_OBSERVATION = Object.freeze(new RealmError("outcome_unknown", "control channel observation was retired"));

/** Retiring a channel ends its observations; its transport still owns dispatched requests. */
export class ControlChannel {
  readonly control: HostControl;
  /** The Host revision of the last projection whose plans were scheduled over this channel. */
  projection?: string;
  readonly #retired = new AbortController();
  #admissions?: Promise<void>;

  constructor(control: HostControl) {
    this.control = control;
  }

  get retired(): boolean {
    return this.#retired.signal.aborted;
  }

  observe<T>(work: (control: HostControl, signal: AbortSignal) => Promise<T>, owner?: AbortSignal): Promise<T> {
    const signal = owner ? AbortSignal.any([owner, this.#retired.signal]) : this.#retired.signal;
    if (signal.aborted) return Promise.reject(signal.reason);
    try {
      return observePromise(work(this.control, signal), signal);
    } catch (error) {
      return Promise.reject(error);
    }
  }

  // Acquire waits for a browser plan on another connection. One outstanding
  // request leaves the control pump and unrelated RPCs room on HTTP/1.1.
  acquire<T>(work: (control: HostControl, signal: AbortSignal) => Promise<T>, owner?: AbortSignal): Promise<T> {
    return this.observe((control, signal) => {
      const previous = this.#admissions;
      const reservation = Promise.withResolvers<void>();
      this.#admissions = reservation.promise;
      const dispatch = async () => {
        if (previous) await previous;
        signal.throwIfAborted();
        return work(control, signal);
      };
      return dispatch().finally(() => {
        if (this.#admissions === reservation.promise) this.#admissions = undefined;
        reservation.resolve();
      });
    }, owner);
  }

  assertLive(): void {
    this.#retired.signal.throwIfAborted();
  }

  retire(): void {
    this.#retired.abort(RETIRED_OBSERVATION);
  }
}

/** A replacement may resume an original operation after its prior observation exits. */
export class ControlOperation<T> {
  #pending?: { readonly channel: ControlChannel; readonly work: Promise<T> };

  run(channel: ControlChannel, work: () => Promise<T>): Promise<T> {
    const previous = this.#pending;
    if (previous) {
      if (previous.channel === channel) return previous.work;
      const resume = () => this.run(channel, work);
      return previous.work.then(resume, resume);
    }
    const completion = Promise.withResolvers<T>();
    const pending = {
      channel,
      work: completion.promise.finally(() => {
        if (this.#pending === pending) this.#pending = undefined;
      }),
    };
    this.#pending = pending;
    try {
      work().then(completion.resolve, completion.reject);
    } catch (error) {
      completion.reject(error);
    }
    return pending.work;
  }
}

// A refusal excludes effects from this call, not from earlier uncertain dispatches.
export function isControlRefusal(error: unknown): boolean {
  return error instanceof RealmError && CONTROL_REFUSAL_CODES.some((code) => code === error.code);
}
