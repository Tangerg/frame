import { RealmError } from "./error.js";
import type { Lifetime } from "@frame/sdk";
import type { ControlInputs, ControlOutputs } from "../protocol.generated.js";
import { CONTROL_REFUSAL_CODES } from "../protocol.generated.js";
import { observePromise } from "../promise-observation.js";

/**
 * - connected: admits new work.
 * - paused: waits for the next projection from the Host.
 * - cleanupOnly: the Host sealed this Realm, so only cleanup continues.
 * - closed: admits no work.
 */
export type ConnectionState = "connected" | "paused" | "cleanupOnly" | "closed";

export interface HostControl {
  request<K extends keyof ControlInputs>(
    method: K,
    input: ControlInputs[K],
    signal?: AbortSignal,
  ): Promise<ControlOutputs[K]>;
  close(): Promise<unknown>;
}

// V8 keeps the call sites of an Error alive, and an AbortSignal keeps its reason.
const RETIRED_OBSERVATION = Object.freeze(
  new RealmError("outcome_unknown", "the connection to the Host was replaced or closed before the answer arrived"),
);

export class ControlChannel {
  readonly control: HostControl;
  revision?: string;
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

  // Browsers allow few HTTP/1.1 connections per origin, and an acquire holds one.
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

function isControlRefusal(error: unknown): boolean {
  return error instanceof RealmError && CONTROL_REFUSAL_CODES.some((code) => code === error.code);
}
