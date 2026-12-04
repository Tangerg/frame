import { PassThrough } from "node:stream";
import { onTestFinished } from "vitest";
import { serve, type ProcessUnit } from "./index.js";
import type { ServiceContract } from "./contract.js";
import type { Imports, Exports } from "./unit.js";
import { Peer } from "./peer.js";
import profile from "./wire-profile.generated.json" with { type: "json" };

const { wire } = profile;

export type HostDispatch = (
  peer: Peer,
  method: string,
  params: unknown,
  signal: AbortSignal,
) => Promise<unknown>;

export async function prepareUnit<I extends Imports, E extends Exports>(
  unit: ProcessUnit<I, E>,
  imports: unknown = {},
  dispatch: HostDispatch = async () => true,
) {
  const input = new PassThrough();
  const output = new PassThrough();
  const serving = serve(unit, { input, output });
  const host = new Peer(output, input);
  const running = host.run((method, params, signal) =>
    dispatch(host, method, params, signal),
  );
  const settled = Promise.allSettled([serving, running]);
  onTestFinished(async () => {
    input.end();
    await settled;
  });
  const signal = new AbortController().signal;
  await host.request(
    wire.methods.hello,
    { protocol: profile.protocol, maxFrameBytes: wire.maxFrameBytes },
    signal,
  );
  await host.request(wire.methods.prepare, { imports }, signal);
  return { host, signal, input, output, serving, settled };
}

export async function connectUnit<I extends Imports, E extends Exports>(
  unit: ProcessUnit<I, E>,
  imports?: unknown,
  dispatch?: HostDispatch,
) {
  const session = await prepareUnit(unit, imports, dispatch);
  await session.host.request(wire.methods.activate, {}, session.signal);
  return session;
}

export function serviceBinding(slot: string, contract: ServiceContract) {
  return {
    [slot]: [
      {
        handle: `host-${slot}`,
        source: {
          installationId: "host",
          release: "a".repeat(64),
          unitId: "host-unit",
          export: slot,
          contract: {
            name: contract.descriptor.reference,
            version: "1",
            digest: contract.identity,
            mode: "portable",
            kind: "service",
          },
        },
      },
    ],
  };
}
