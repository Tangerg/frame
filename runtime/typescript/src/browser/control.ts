import { RealmError } from "./error.js";
import type { Lifetime } from "@frame/sdk";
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
export interface HostControl {
  request<K extends keyof ControlInputs>(
    method: K,
    input: ControlInputs[K],
    signal?: AbortSignal,
  ): Promise<ControlOutputs[K]>;
  /** Cancels and joins what this transport still has in flight. */
  close(): Promise<unknown>;
}

// Request signals can outlive their channel; their reason must not retain its stack receivers.
const RETIRED_OBSERVATION = Object.freeze(new RealmError("outcome_unknown", "control channel observation was retired"));

/** Retiring a channel ends its observations; its transport still owns dispatched requests. */
export class ControlChannel {
  readonly control: HostControl;
  /** The Host revision of the last projection whose plans were scheduled over this channel. */
  projection?: string;
  readonly #retired = new AbortController();
  #acquisitions: Promise<void> = Promise.resolve();

  constructor(control: HostControl) {
    this.control = control;
  }

  get retired(): boolean {
    return this.#retired.signal.aborted;
  }

  request<K extends keyof ControlInputs>(
    method: K,
    input: ControlInputs[K],
    owner?: AbortSignal,
  ): Promise<ControlOutputs[K]> {
    return this.#observe((signal) => this.control.request(method, input, signal), owner);
  }

  // Acquire waits for a browser plan on another connection. One outstanding
  // request leaves the control pump and unrelated RPCs room on HTTP/1.1.
  acquire<T>(select: (signal: AbortSignal) => Promise<T>, owner?: AbortSignal): Promise<T> {
    return this.#observe((signal) => {
      const turn = this.#acquisitions.then(() => {
        signal.throwIfAborted();
        return select(signal);
      });
      const settled = () => {};
      this.#acquisitions = turn.then(settled, settled);
      return turn;
    }, owner);
  }

  async #observe<T>(work: (signal: AbortSignal) => Promise<T>, owner?: AbortSignal): Promise<T> {
    const signal = owner ? AbortSignal.any([owner, this.#retired.signal]) : this.#retired.signal;
    signal.throwIfAborted();
    return observePromise(work(signal), signal);
  }

  assertLive(): void {
    this.#retired.signal.throwIfAborted();
  }

  retire(): void {
    this.#retired.abort(RETIRED_OBSERVATION);
  }
}

/**
 * Asks the Host about something that owner holds. A refusal is final, so the
 * owner is released before it is reported. Every other failure leaves open what
 * the Host did, and asking again under the same name settles that.
 */
export async function askHost<K extends keyof ControlInputs>(
  owner: Lifetime,
  channel: ControlChannel,
  method: K,
  input: ControlInputs[K],
): Promise<ControlOutputs[K]> {
  try {
    return await owner.withWork((signal) => channel.request(method, input, signal));
  } catch (error) {
    if (isControlRefusal(error)) await owner.close();
    throw error;
  }
}

/** Whether the Host decided against a request, which then had no effect and has none when it is repeated. */
export function isControlRefusal(error: unknown): boolean {
  return error instanceof RealmError && CONTROL_REFUSAL_CODES.some((code) => code === error.code);
}
