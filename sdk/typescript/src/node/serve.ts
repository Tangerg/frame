/// <reference types="node" preserve="true" />
import type { Readable, Writable } from "node:stream";
import { closeFailure } from "../lifetime.js";
import { Instance } from "./instance.js";
import { Peer } from "./peer.js";
import {
  captureUnit,
  type Exports,
  type Imports,
  type ProcessUnit,
} from "./unit.js";

export async function serve<I extends Imports, E extends Exports>(
  unit: ProcessUnit<I, E>,
  options: { input?: Readable; output?: Writable } = {},
): Promise<void> {
  const captured = captureUnit(unit);
  const peer = new Peer(
    options.input ?? process.stdin,
    options.output ?? process.stdout,
  );
  const instance = new Instance(captured, peer);
  peer.signal.addEventListener("abort", () => instance.lifetime.beginClose(), {
    once: true,
  });
  const [transport] = await Promise.allSettled([
    peer.run((name, params, signal) => instance.dispatch(name, params, signal)),
  ]);
  const failure = closeFailure(await instance.lifetime.close());
  if (transport.status === "rejected") {
    if (failure)
      throw new AggregateError(
        [transport.reason, failure],
        "process transport and cleanup failed",
      );
    throw transport.reason;
  }
  if (failure) throw failure;
}
