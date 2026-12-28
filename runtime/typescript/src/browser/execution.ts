import { contractText, RealmError } from "./error.js";
import {
  sameContract,
  type Awaitable,
  type ContractRef,
  type Contribution,
  type Lifetime,
  type Unit,
} from "@frame/sdk";
import { canonicalJSON, parseJSON } from "@frame/sdk/json";
import type {
  ExportDeclaration,
  Import,
  LocalPlan,
  PreparedObject,
  ReadyReport,
  RemoteImport,
} from "../protocol.generated.js";
import { askHost, type ControlChannel } from "./control.js";
import type { RealmObject, RealmObjects } from "./objects.js";
import type { RealmScope } from "./scope.js";

export interface UnitAdapters {
  load(plan: LocalPlan, lifetime: Lifetime): Awaitable<Unit>;
  remote(binding: RemoteImport, lifetime: Lifetime): Awaitable<NonNullable<unknown>>;
}

type Providers = ReadonlyMap<string, RealmObject>;

const mismatch = (message: string) => new RealmError("contract_mismatch", message);

function checkNames(record: object, names: readonly string[], unknown: string, missing: string): void {
  const extra = Object.keys(record).find((name) => !names.includes(name));
  if (extra !== undefined) throw mismatch(`${unknown} ${extra}`);
  const absent = names.find((name) => !Object.hasOwn(record, name));
  if (absent !== undefined) throw mismatch(`${missing} ${absent}`);
}

function approvedContract({ local, remote, absent }: Import, providers: Providers): ContractRef {
  if (local !== undefined) return providers.get(local)!.reference.contract;
  return absent ?? remote!.source.contract;
}

function checkContract(slot: string, declared: ContractRef, approved: ContractRef): void {
  if (!sameContract(declared, approved)) {
    throw mismatch(
      `${slot} of the module has the contract ${contractText(declared)}, but the Host approved a different one, ${contractText(approved)}`,
    );
  }
}

function checkDeclaration({ unit }: LocalPlan, providers: Providers, { id, imports, exports }: Unit): void {
  const { unitId } = unit.source;
  if (id !== unitId) throw mismatch(`the module ${unit.module.path} declares the unit ${id}, not ${unitId}`);
  checkNames(
    imports,
    unit.imports.map(({ slot }) => slot),
    "the Host did not approve the import",
    `unit ${id} does not declare the import`,
  );
  for (const approved of unit.imports) {
    const { contract, optional } = imports[approved.slot]!;
    checkContract(`import ${approved.slot}`, contract.ref, approvedContract(approved, providers));
    if (approved.absent && !optional) {
      throw mismatch(`unit ${id} needs the import ${approved.slot}, which has no provider`);
    }
  }
  checkNames(
    exports,
    unit.exports.map(({ name }) => name),
    "the Host did not approve the export",
    `unit ${id} does not declare the export`,
  );
  for (const { name, contract } of unit.exports) {
    checkContract(`export ${name}`, exports[name]!.ref, contract);
  }
}

function preparedExport(
  { name, contract: { kind } }: ExportDeclaration,
  exported: unknown,
): { value: unknown; metadataJson?: string } {
  if (kind !== "point") {
    if (kind === "service" && exported == null) throw mismatch(`setup returned no service for the export ${name}`);
    return { value: exported };
  }
  const { metadata, value } = (exported ?? {}) as Partial<Contribution<unknown, unknown>>;
  if (metadata === undefined || value == null) {
    throw mismatch(`setup returned no metadata or no value for the export ${name}`);
  }
  return { value, metadataJson: canonicalJSON(metadata) };
}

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
    const providers = new Map(
      imports.flatMap(({ local }) => (local === undefined ? [] : [[local, this.#objects.borrow(local, lifetime)]])),
    );
    const definition = await lifetime.run(() => this.#adapters.load(plan, lifetime));
    checkDeclaration(plan, providers, definition);
    const values: Record<string, unknown> = Object.create(null);
    for (const { slot, local, remote } of imports) {
      if (remote) {
        values[slot] = await lifetime.run(() => this.#adapters.remote(remote, lifetime));
      } else {
        values[slot] = local === undefined ? undefined : providers.get(local)!.value;
      }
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
    checkNames(
      exported,
      exports.map(({ name }) => name),
      "setup returned the undeclared export",
      "setup did not return the export",
    );
    return exports.map((declared) => {
      const { name, contract } = declared;
      const { value, ...described } = preparedExport(declared, exported[name]);
      const { objectId } = this.#objects.provide(name, contract, value, this.scope.lifetime);
      return { export: name, objectId, ...described };
    });
  }
}
