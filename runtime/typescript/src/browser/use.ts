import { RealmError } from "./error.js";
import { sameContract, type Awaitable, type CloseOutcome, type Contract, type Lifetime } from "@frame/sdk";
import type { AcquiredUse, ExitScope } from "../protocol.generated.js";
import type { ControlChannel } from "./control.js";
import type { ObjectRef, RealmObject, RealmObjects } from "./objects.js";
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

function useView(
  { name, lifetime }: RealmScope,
  borrowed: ReadonlyMap<string, RealmObject>,
  assertConnected: () => void,
): Use {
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

/** One Use that the Host acquired for this Runtime. */
export class BrowserUse {
  readonly scope: RealmScope;
  readonly #acquired: AcquiredUse;
  #view?: Use;

  constructor(acquired: AcquiredUse, scope: RealmScope) {
    this.#acquired = acquired;
    this.scope = scope;
  }

  /** Borrows the objects once the Host has admitted this Runtime. Repeating it returns the same Use. */
  async open(channel: ControlChannel, objects: RealmObjects, assertConnected: () => void): Promise<Use> {
    await this.scope.admit(channel);
    this.#view ??= this.#borrow(objects, assertConnected);
    return this.#view;
  }

  #borrow(objects: RealmObjects, assertConnected: () => void): Use {
    const { lifetime } = this.scope;
    try {
      const borrowed = new Map(this.#acquired.objects.map((id) => [id, objects.borrow(id, lifetime)]));
      return useView(this.scope, borrowed, assertConnected);
    } catch (error) {
      lifetime.beginClose();
      throw error;
    }
  }
}
