import { RealmError } from "./error.js";
import {
  sameContract,
  type Awaitable,
  type ContractRef,
  type Contribution,
  type Lifetime,
  type Unit,
} from "@frame/sdk";
import { canonicalJSON, parseJSON } from "@frame/sdk/json";
import type { Import, LocalPlan, PreparedObject, ReadyReport, RemoteImport } from "../protocol.generated.js";
import { askHost, type ControlChannel } from "./control.js";
import type { RealmObject, RealmObjects } from "./objects.js";
import type { RealmScope } from "./scope.js";

export interface UnitAdapters {
  load(plan: LocalPlan, lifetime: Lifetime): Awaitable<Unit>;
  remote(binding: RemoteImport, lifetime: Lifetime): Awaitable<NonNullable<unknown>>;
}

type Providers = ReadonlyMap<string, RealmObject>;

const mismatch = (message: string) => new RealmError("contract_mismatch", message);

function hasExactly(record: object, names: readonly string[]): boolean {
  return Object.keys(record).length === names.length && names.every((name) => Object.hasOwn(record, name));
}

function approvedContract({ local, remote, absent }: Import, providers: Providers): ContractRef {
  if (local !== undefined) return providers.get(local)!.reference.contract;
  return absent ?? remote!.source.contract;
}

// The Host approved the bytes of a module, not what those bytes declare.
function checkDeclaration({ unit }: LocalPlan, providers: Providers, { id, imports, exports }: Unit): void {
  if (id !== unit.source.unitId) throw mismatch("module does not declare the approved unit");
  const slots = unit.imports.map(({ slot }) => slot);
  const bound = (approved: Import) => {
    const { contract, optional } = imports[approved.slot]!;
    return sameContract(contract.ref, approvedContract(approved, providers)) && (optional || !approved.absent);
  };
  if (!hasExactly(imports, slots) || !unit.imports.every(bound))
    throw mismatch("module imports differ from the approved bindings");
  const names = unit.exports.map(({ name }) => name);
  if (
    !hasExactly(exports, names) ||
    !unit.exports.every(({ name, contract }) => sameContract(exports[name]!.ref, contract))
  )
    throw mismatch("module exports differ from the approved declaration");
}

/** What setup returned for one export: the value to provide and, for a Point, its metadata. */
function preparedExport({ kind }: ContractRef, exported: unknown): { value: unknown; metadataJson?: string } {
  if (kind !== "point") {
    if (kind === "service" && exported == null) throw mismatch("service implementation is missing");
    return { value: exported };
  }
  const { metadata, value } = (exported ?? {}) as Partial<Contribution<unknown, unknown>>;
  if (metadata === undefined || value == null) throw mismatch("point export requires metadata and a value");
  return { value, metadataJson: canonicalJSON(metadata) };
}

/**
 * One approved preparation of a Unit. Its Host or a failure ends it. Losing the
 * channel does not: the one in charge afterwards reports the same result.
 */
export class BrowserExecution {
  readonly plan: LocalPlan;
  readonly scope: RealmScope;
  readonly #adapters: UnitAdapters;
  readonly #objects: RealmObjects;
  #report?: Promise<ReadyReport>;

  constructor(plan: LocalPlan, scope: RealmScope, adapters: UnitAdapters, objects: RealmObjects) {
    this.plan = plan;
    this.scope = scope;
    this.#adapters = adapters;
    this.#objects = objects;
  }

  /** Repeating this prepares nothing twice. It asks again what the Host has yet to answer. */
  async prepare(channel: () => ControlChannel): Promise<void> {
    await this.scope.admit(channel());
    this.#report ??= this.#prepareOnce();
    const report = await this.#report;
    await askHost(this.scope.lifetime, channel(), "ready", report);
  }

  async #prepareOnce(): Promise<ReadyReport> {
    try {
      return { executionId: this.plan.executionId, objects: await this.#setup() };
    } catch (error) {
      await this.scope.lifetime.close();
      throw error;
    }
  }

  async #setup(): Promise<PreparedObject[]> {
    const { plan } = this;
    const { lifetime } = this.scope;
    const { imports, configurationJson } = plan.unit;
    // The providers stay as long as this execution, so they are borrowed before any of it runs.
    const providers = new Map(
      imports.flatMap(({ local }) => (local === undefined ? [] : [[local, this.#objects.borrow(local, lifetime)]])),
    );
    const definition = await lifetime.run(() => this.#adapters.load(plan, lifetime));
    checkDeclaration(plan, providers, definition);
    const values: Record<string, unknown> = Object.create(null);
    for (const { slot, local, remote } of imports) {
      if (remote) values[slot] = await lifetime.run(() => this.#adapters.remote(remote, lifetime));
      else values[slot] = local === undefined ? undefined : providers.get(local)!.value;
    }
    const context = Object.freeze({
      imports: Object.freeze(values),
      configuration: parseJSON(configurationJson),
      lifetime,
    });
    return this.#provide(await lifetime.run(() => definition.setup(context as Parameters<Unit["setup"]>[0])));
  }

  #provide(exported: Readonly<Record<string, unknown>>): PreparedObject[] {
    const { exports } = this.plan.unit;
    const names = exports.map(({ name }) => name);
    if (!hasExactly(exported, names)) throw mismatch("actual export set differs from its declaration");
    return exports.map(({ name, contract }) => {
      const { value, ...described } = preparedExport(contract, exported[name]);
      const { objectId } = this.#objects.provide(name, contract, value, this.scope.lifetime);
      return { export: name, objectId, ...described };
    });
  }
}
