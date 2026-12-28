import { RealmError } from "./error.js";
import type { ContractRef, Lifetime } from "@frame/sdk";
import { onRelease } from "./scope.js";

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

export class RealmObjects {
  readonly #provided = new Map<string, RealmObject>();

  provide(name: string, contract: ContractRef, value: unknown, lifetime: Lifetime): ObjectRef {
    const reference = Object.freeze({ objectId: crypto.randomUUID(), name, contract });
    this.#provided.set(reference.objectId, { reference, value, lifetime });
    onRelease(lifetime, () => this.#provided.delete(reference.objectId));
    return reference;
  }

  borrow(objectId: string, consumer: Lifetime): RealmObject {
    const object = this.#provided.get(objectId);
    if (!object || object.lifetime.closing) {
      throw new RealmError("stale_binding", "the unit that provides a value has ended");
    }
    consumer.dependsOn(object.lifetime);
    return object;
  }
}
