import { type Awaitable, type Lifetime } from "../index.js";
import type { ExportRef } from "./profile.generated.js";
import { identity } from "../identity.js";
import { Capability, type Client, type Handlers, type ServiceContract } from "./contract.js";

export const optional = <C extends ServiceContract>(contract: C) =>
  Object.freeze({ contract, cardinality: "optional" as const });
export const collection = <C extends ServiceContract>(contract: C) =>
  Object.freeze({ contract, cardinality: "many" as const });
export type Import =
  ServiceContract | { readonly contract: ServiceContract; readonly cardinality: "optional" | "many" };
export type Imports = Readonly<Record<string, Import>>;
export interface Provider<C extends ServiceContract> {
  readonly source: ExportRef;
  readonly client: Client<C>;
}
export type Exports = Readonly<Record<string, ServiceContract>>;
// A conditional type distributes only over a naked type parameter.
type Binding<S extends Import> = S extends ServiceContract
  ? Client<S>
  : S extends { contract: infer C extends ServiceContract; cardinality: infer K extends "optional" | "many" }
    ? { optional: Client<C> | undefined; many: readonly Provider<C>[] }[K]
    : never;

export type Imported<I extends Imports> = { readonly [K in keyof I]: Binding<I[K]> };

export interface Activation {
  start(job: (signal: AbortSignal) => Awaitable<void>): void;
}
export interface ProcessUnit<I extends Imports, E extends Exports> {
  id: string;
  imports: I;
  exports: E;
  setup(context: {
    readonly imports: Imported<I>;
    readonly lifetime: Lifetime;
    onActivate(start: (work: Activation) => Awaitable<void>): void;
  }): Awaitable<{ readonly [K in keyof E]: Handlers<E[K]> }>;
}

interface ImportSlot {
  readonly contract: ServiceContract;
  readonly cardinality: "one" | "optional" | "many";
}

export type CapturedUnit<I extends Imports, E extends Exports> = Omit<ProcessUnit<I, E>, "imports"> & {
  readonly imports: Readonly<Record<string, ImportSlot>>;
};

export function captureUnit<const I extends Imports, const E extends Exports>(
  unit: ProcessUnit<I, E>,
): CapturedUnit<I, E> {
  const id = unit.id;
  const sourceImports = { ...unit.imports };
  const exports = Object.freeze({ ...unit.exports });
  const setup = unit.setup;
  identity(id, "the ID of a unit");
  if (typeof setup !== "function") throw new TypeError(`setup of unit ${id} must be a function`);
  const imports: Record<string, ImportSlot> = Object.create(null);
  for (const [name, token] of Object.entries(sourceImports)) {
    identity(name, `the name of an import of unit ${id}`);
    if (token instanceof Capability) {
      imports[name] = Object.freeze({ contract: token, cardinality: "one" });
      continue;
    }
    const { contract, cardinality } = token as Exclude<Import, ServiceContract>;
    if (!(contract instanceof Capability) || (cardinality !== "many" && cardinality !== "optional")) {
      throw new TypeError(`import ${name} of unit ${id} must be a Capability, optional(…) or collection(…)`);
    }
    imports[name] = Object.freeze({ contract, cardinality });
  }
  for (const [name, contract] of Object.entries(exports)) {
    identity(name, `the name of an export of unit ${id}`);
    if (!(contract instanceof Capability)) throw new TypeError(`export ${name} of unit ${id} must be a Capability`);
  }
  const capturedSetup: ProcessUnit<I, E>["setup"] = (context) => Reflect.apply(setup, unit, [context]);
  return Object.freeze({ id, imports: Object.freeze(imports), exports, setup: capturedSetup });
}
