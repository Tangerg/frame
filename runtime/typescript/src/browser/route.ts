import type { Awaitable, Lifetime } from "@frame/sdk";
import { whileOpen } from "./scope.js";

/** Delivers a native event for as long as the Use that carries it is open. */
export interface EventRoute<T> {
  dispatch(payload: T): Promise<void>;
}

export function openRoute<T>(
  use: Lifetime,
  listener: (payload: T, signal: AbortSignal) => Awaitable<void>,
  assertConnected: () => void,
): EventRoute<T> {
  const open = whileOpen(use, { listener, assertConnected });
  return Object.freeze({
    dispatch: async (payload: T) => {
      const { listener, assertConnected } = open();
      assertConnected();
      await use.run((signal) => listener(payload, signal));
    },
  });
}
