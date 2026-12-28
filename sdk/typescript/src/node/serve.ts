/// <reference types="node" preserve="true" />
import type { Readable, Writable } from "node:stream";
import { closeFailure } from "../lifetime.js";
import { Instance } from "./instance.js";
import { Peer, type FailureLog } from "./peer.js";
import { captureUnit, type Exports, type Imports, type ProcessUnit } from "./unit.js";

export interface ServeOptions {
  input?: Readable;
  output?: Writable;
  /**
   * Receives the errors of this unit's code. The Host learns only that the outcome
   * of its request is unknown. The default is `console.error`.
   */
  log?: FailureLog;
}

export async function serve<I extends Imports, E extends Exports>(
  unit: ProcessUnit<I, E>,
  { input = process.stdin, output = process.stdout, log = console.error }: ServeOptions = {},
): Promise<void> {
  const captured = captureUnit(unit);
  const peer = new Peer(input, output, log);
  const instance = new Instance(captured, peer);
  peer.signal.addEventListener("abort", () => instance.lifetime.beginClose(), { once: true });
  const [transport] = await Promise.allSettled([
    peer.run((name, params, signal) => instance.dispatch(name, params, signal)),
  ]);
  const failure = closeFailure(await instance.lifetime.close());
  if (transport.status === "rejected") {
    if (failure) {
      throw new AggregateError([transport.reason, failure], "the connection and the cleanup of the unit failed");
    }
    throw transport.reason;
  }
  if (failure) throw failure;
}
