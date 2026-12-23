import type { Awaitable, CloseOutcome } from "@frame/sdk";
import { whileOpen } from "./scope.js";
import type { Use } from "./use.js";

/** Delivers a native event within the Use that carries it. */
export interface EventRoute<T> {
  dispatch(payload: T): Promise<void>;
  close(signal?: AbortSignal): Promise<CloseOutcome>;
}

export function eventRoute<T>(
  use: Use,
  listener: (payload: T, signal: AbortSignal) => Awaitable<void>,
  assertConnected: () => void,
): EventRoute<T> {
  const open = whileOpen(use.lifetime, { listener, assertConnected });
  return Object.freeze({
    dispatch: async (payload: T) => {
      const { listener, assertConnected } = open();
      assertConnected();
      await use.lifetime.run((signal) => listener(payload, signal));
    },
    close: (signal?: AbortSignal) => use.close(signal),
  });
}
