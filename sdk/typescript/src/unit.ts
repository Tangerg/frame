import { type ContractValue, Event, type Optional, Point, Service } from "./contracts.js";
import { identity } from "./identity.js";
import { type Awaitable, type Lifetime } from "./lifetime.js";

export type Imports = Readonly<Record<string, Service<unknown> | Optional<Service<unknown>>>>;
export type Exports = Readonly<Record<string, Service<unknown> | Point<unknown, unknown> | Event<unknown>>>;
export type Imported<R extends Imports> = {
  readonly [K in keyof R]: R[K] extends Optional<infer T> ? ContractValue<T> | undefined : ContractValue<R[K]>;
};
export type Exported<P extends Exports> = {
  readonly [K in keyof P]: P[K] extends Point<infer M, infer V> ? Contribution<M, V> : ContractValue<P[K]>;
};

export interface Contribution<M, V> {
  readonly metadata: M;
  readonly value: V;
}

export function contribution<M, V>(metadata: M, value: V): Contribution<M, V> {
  return Object.freeze({ metadata, value });
}

export interface Setup<R extends Imports> {
  readonly imports: Imported<R>;
  readonly configuration: unknown;
  readonly lifetime: Lifetime;
}

export interface UnitDefinition<R extends Imports = Imports, P extends Exports = Exports> {
  readonly id: string;
  readonly imports: R;
  readonly exports: P;
  setup(context: Setup<R>): Awaitable<Exported<P>>;
}

type CapturedSlot<T> = T extends Optional<infer C> ? Optional<C> : { readonly contract: T; readonly optional: false };

export interface Unit<R extends Imports = Imports, P extends Exports = Exports> extends Omit<
  UnitDefinition<R, P>,
  "imports"
> {
  readonly imports: { readonly [K in keyof R]: CapturedSlot<R[K]> };
}

export function defineUnit<const R extends Imports, const P extends Exports>(
  definition: UnitDefinition<R, P>,
): Unit<R, P> {
  const id = definition.id;
  const declaredImports = { ...definition.imports };
  const exports = Object.freeze({ ...definition.exports });
  const setup = definition.setup;
  identity(id, "the ID of a unit");
  if (typeof setup !== "function") throw new TypeError(`setup of unit ${id} must be a function`);
  const imports: Record<string, CapturedSlot<Imports[string]>> = Object.create(null);
  for (const [name, declared] of Object.entries(declaredImports)) {
    identity(name, `the name of an import of unit ${id}`);
    if (declared instanceof Service) {
      imports[name] = Object.freeze({ contract: declared, optional: false });
      continue;
    }
    const contract = declared.contract;
    const optional = declared.optional;
    if (!(contract instanceof Service) || optional !== true) {
      throw new TypeError(`import ${name} of unit ${id} must be a Service or optional(Service)`);
    }
    imports[name] = Object.freeze({ contract, optional });
  }
  for (const [name, contract] of Object.entries(exports)) {
    identity(name, `the name of an export of unit ${id}`);
    if (!(contract instanceof Service) && !(contract instanceof Point) && !(contract instanceof Event)) {
      throw new TypeError(`export ${name} of unit ${id} must be a Service, a Point or an Event`);
    }
  }
  return Object.freeze({
    id,
    imports: Object.freeze(imports) as Unit<R, P>["imports"],
    exports,
    setup: setup.bind(definition),
  });
}
