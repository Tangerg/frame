import { type Awaitable, type Lifetime } from "../index.js";
import { validName } from "../identity.js";
import { Capability, type Client, type Handlers, type ServiceContract } from "./contract.js";

export const optional = <C extends ServiceContract>(contract: C) =>
  Object.freeze({ contract, cardinality: "optional" as const });
export const collection = <C extends ServiceContract>(contract: C) =>
  Object.freeze({ contract, cardinality: "many" as const });
export type Import =
  ServiceContract | { readonly contract: ServiceContract; readonly cardinality: "optional" | "many" };
export type Imports = Readonly<Record<string, Import>>;
/** The export the host approved for one member of a collection. */
export interface ProviderSource {
  readonly installationId: string;
  readonly release: string;
  readonly unitId: string;
  readonly export: string;
}
// Members of a collection are told apart only by their source.
export interface Provider<C extends ServiceContract> {
  readonly source: ProviderSource;
  readonly client: Client<C>;
}
export type Exports = Readonly<Record<string, ServiceContract>>;
// Distribute over the declaration itself. An indexed access to a dynamic
// slot would otherwise collapse a union of cardinalities to one binding.
type Binding<S extends Import> = S extends ServiceContract
  ? Client<S>
  : S extends { contract: infer C extends ServiceContract; cardinality: infer K extends "optional" | "many" }
    ? { optional: Client<C> | undefined; many: readonly Provider<C>[] }[K]
    : never;

export type Imported<I extends Imports> = { readonly [K in keyof I]: Binding<I[K]> };

export function isProviderCollection<C extends ServiceContract>(
  binding: Client<C> | readonly Provider<C>[] | undefined,
): binding is readonly Provider<C>[] {
  return Array.isArray(binding);
}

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

// The author can use a bare required capability. The session only sees
// frozen slots with an explicit cardinality.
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
  if (!validName(id) || typeof setup !== "function") throw new TypeError("invalid process unit");
  const imports: Record<string, ImportSlot> = Object.create(null);
  for (const [name, token] of Object.entries(sourceImports)) {
    if (!validName(name)) throw new TypeError("invalid import declaration");
    if (token instanceof Capability) {
      imports[name] = Object.freeze({ contract: token, cardinality: "one" });
      continue;
    }
    if (!("contract" in token)) throw new TypeError("invalid import declaration");
    const captured = Object.freeze({ contract: token.contract, cardinality: token.cardinality });
    if (
      !(captured.contract instanceof Capability) ||
      (captured.cardinality !== "many" && captured.cardinality !== "optional")
    )
      throw new TypeError("invalid import declaration");
    imports[name] = captured;
  }
  for (const [name, contract] of Object.entries(exports)) {
    if (!validName(name) || !(contract instanceof Capability)) throw new TypeError("invalid export declaration");
  }
  const capturedSetup: ProcessUnit<I, E>["setup"] = (context) => Reflect.apply(setup, unit, [context]);
  return Object.freeze({ id, imports: Object.freeze(imports), exports, setup: capturedSetup });
}
