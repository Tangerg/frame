import { RealmError } from "./error.js";
import { sameContract, type Awaitable, type CloseOutcome, type Contract, type Lifetime } from "@frame/sdk";
import type { ExitScope } from "../protocol.generated.js";
import type { ObjectRef, RealmObjects } from "./objects.js";
import { whileOpen, type RealmScope } from "./scope.js";

export interface Use {
  /** Names this Use as the owner of a delegated one. */
  readonly scope: ExitScope;
  /** What this Use borrows, in the order in which it was selected. */
  readonly objects: readonly ObjectRef[];
  readonly lifetime: Lifetime;
  with<T, R>(
    reference: ObjectRef,
    contract: Contract<T>,
    work: (value: T, signal: AbortSignal) => Awaitable<R>,
  ): Promise<R>;
  close(signal?: AbortSignal): Promise<CloseOutcome>;
  wait(signal?: AbortSignal): Promise<CloseOutcome>;
}

/** Lends the acquired objects within a scope that the Host has admitted. They stay provided until it has exited. */
export function openUse(
  { name, lifetime }: RealmScope,
  acquired: readonly string[],
  objects: RealmObjects,
  assertConnected: () => void,
): Use {
  const borrowed = new Map(acquired.map((id) => [id, objects.borrow(id, lifetime)]));
  const open = whileOpen(lifetime, { borrowed, assertConnected });
  return Object.freeze({
    scope: name,
    objects: Object.freeze([...borrowed.values()].map(({ reference }) => reference)),
    lifetime,
    with: async <T, R>(
      { objectId }: ObjectRef,
      { ref }: Contract<T>,
      work: (value: T, signal: AbortSignal) => Awaitable<R>,
    ) => {
      const { borrowed, assertConnected } = open();
      assertConnected();
      const object = borrowed.get(objectId);
      if (!object || !sameContract(ref, object.reference.contract))
        throw new RealmError("permission_denied", "this Use borrows no such value");
      return lifetime.run((signal) => work(object.value as T, signal));
    },
    close: (signal?: AbortSignal) => lifetime.close(signal),
    wait: (signal?: AbortSignal) => lifetime.wait(signal),
  });
}
