import { RealmError } from "./error.js";
import type { ContractRef, Lifetime } from "@frame/sdk";

/** Names a value that this Realm provides. The Host knows it by its objectId alone. */
export interface ObjectRef {
  readonly objectId: string;
  readonly name: string;
  readonly contract: ContractRef;
}

export interface RealmObject {
  readonly reference: ObjectRef;
  readonly value: unknown;
  readonly lifetime: Lifetime;
}

/** The values behind every object ID that this Runtime gave its Host. */
export class RealmObjects {
  readonly #provided = new Map<string, RealmObject>();

  /** Provides the value until its lifetime is released. */
  provide(name: string, contract: ContractRef, value: unknown, lifetime: Lifetime): ObjectRef {
    const reference = Object.freeze({ objectId: crypto.randomUUID(), name, contract });
    this.#provided.set(reference.objectId, { reference, value, lifetime });
    lifetime.observeExit((outcome) => {
      if (outcome.status === "released") this.#provided.delete(reference.objectId);
    });
    return reference;
  }

  /** Keeps the object provided until its consumer is released. */
  borrow(objectId: string, consumer: Lifetime): RealmObject {
    const object = this.#provided.get(objectId);
    if (!object || object.lifetime.closing)
      throw new RealmError("stale_binding", "the approved object is no longer provided");
    consumer.dependsOn(object.lifetime);
    return object;
  }
}
