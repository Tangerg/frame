import { ContractModeValues, type ContractRef } from "./protocol.generated.js";

import { FrameError } from "./errors.js";
import { identity, validDigest } from "./identity.js";

export function sameContract(left: ContractRef, right: ContractRef): boolean {
  return (
    left.name === right.name &&
    left.version === right.version &&
    left.digest === right.digest &&
    left.kind === right.kind &&
    left.mode === right.mode
  );
}

function checked(ref: ContractRef, kind: ContractRef["kind"]): ContractRef {
  const captured: ContractRef = {
    name: ref.name,
    version: ref.version,
    digest: ref.digest,
    kind: ref.kind,
    mode: ref.mode,
  };
  identity(captured.name, "contract name");
  identity(captured.version, "contract version");
  if (!validDigest(captured.digest) || captured.kind !== kind || !ContractModeValues.includes(captured.mode)) {
    throw new FrameError("contract_mismatch", "invalid published contract reference");
  }
  return Object.freeze(captured);
}

// Declaration emit strips private field types. A protected, module-local
// symbol preserves each class's nominal identity and its type arguments.
declare const contractType: unique symbol;

export class Service<T> {
  declare protected readonly [contractType]: T;
  readonly ref: ContractRef;

  constructor(ref: ContractRef) {
    this.ref = checked(ref, "service");
    Object.freeze(this);
  }
}

export class Point<M, V> {
  declare protected readonly [contractType]: readonly [M, V];
  readonly ref: ContractRef;

  constructor(ref: ContractRef) {
    this.ref = checked(ref, "point");
    Object.freeze(this);
  }
}

export class Event<T> {
  declare protected readonly [contractType]: T;
  readonly ref: ContractRef;

  constructor(ref: ContractRef) {
    this.ref = checked(ref, "event");
    Object.freeze(this);
  }
}

export type Contract<T> = Service<T> | Point<unknown, T> | Event<T>;
export type ContractValue<T> =
  T extends Service<infer V> ? V : T extends Point<unknown, infer V> ? V : T extends Event<infer V> ? V : never;

export interface Optional<T> {
  readonly contract: T;
  readonly optional: true;
}

export function optional<T extends Service<unknown>>(contract: T): Optional<T> {
  return Object.freeze({ contract, optional: true });
}
