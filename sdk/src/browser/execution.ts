import { captureProtocol } from "../protocol-capture.js";
import {
  FrameError,
  Lifetime,
  Point,
  sameContract,
  type CloseOutcome,
  type Unit,
} from "../index.js";
import { canonicalJSON } from "../json.js";
import type {
  ContractRef,
  Execution,
  Import,
  LocalExport,
  LocalPlan,
  ObjectRef,
  PlanAdmissionDecision,
  PlannedUnit,
  PreparedObject,
  RemoteImport,
} from "../protocol.generated.js";
import { ControlOperation, type ControlChannel } from "./control.js";
import { PreparationAdmission, ReadySubmission } from "./preparation.js";
import { ProofOutbox } from "./outbox.js";

interface OwnedObject {
  readonly reference: ObjectRef;
  readonly lifetime: Lifetime;
  value: unknown;
}

export type ObjectResource = Readonly<OwnedObject>;

export interface UnitResource {
  readonly unit: AdmittedUnit;
  readonly lifetime: Lifetime;
}

export interface ExecutionHandle {
  readonly identity: Execution;
  readonly objects: readonly ObjectRef[];
  close(signal?: AbortSignal): Promise<CloseOutcome>;
  wait(signal?: AbortSignal): Promise<CloseOutcome>;
}

// Terminal handles must not retain Realm indexes or authenticated control callbacks.
function executionView(
  identity: Execution,
  objects: ReadonlyMap<string, ObjectResource>,
  lifetime: Lifetime,
): ExecutionHandle {
  return Object.freeze({
    identity,
    get objects() {
      return Object.freeze(
        [...objects.values()].map((entry) => entry.reference),
      );
    },
    close: (signal?: AbortSignal) => lifetime.close(signal),
    wait: (signal?: AbortSignal) => lifetime.wait(signal),
  });
}

type AdmittedImport = Pick<Import, "slot"> &
  (
    | { readonly local: LocalExport }
    | { readonly remote: RemoteImport }
    | { readonly absent: ContractRef }
  );

export interface AdmittedUnit extends Omit<PlannedUnit, "imports"> {
  readonly imports: readonly AdmittedImport[];
}

function checkDeclaredImports(unit: AdmittedUnit, definition: Unit): void {
  if (Object.keys(definition.imports).length !== unit.imports.length)
    throw new FrameError(
      "contract_mismatch",
      "module imports differ from the approved slots",
    );
  for (const binding of unit.imports) {
    const declared = definition.imports[binding.slot];
    if (!Object.hasOwn(definition.imports, binding.slot) || !declared)
      throw new FrameError(
        "contract_mismatch",
        "module is missing an approved import slot",
      );
    const { contract, optional } = declared;
    const ref = contract?.ref;
    const expected =
      "local" in binding
        ? binding.local.contract
        : "remote" in binding
          ? binding.remote.source.contract
          : binding.absent;
    if (!ref || typeof optional !== "boolean" || !sameContract(ref, expected))
      throw new FrameError(
        "contract_mismatch",
        "import slot contract differs from the approved binding",
      );
    if ("absent" in binding && !optional)
      throw new FrameError(
        "contract_mismatch",
        "required import was approved as absent",
      );
  }
}

function checkDeclaredExports(unit: PlannedUnit, definition: Unit): void {
  if (Object.keys(definition.exports).length !== unit.exports.length)
    throw new FrameError(
      "contract_mismatch",
      "module exports differ from the approved declaration",
    );
  for (const declared of unit.exports) {
    const exported = definition.exports[declared.name];
    if (
      !Object.hasOwn(definition.exports, declared.name) ||
      !exported ||
      !sameContract(exported.ref, declared.contract)
    )
      throw new FrameError(
        "contract_mismatch",
        "module exports an unapproved contract",
      );
  }
}

function pointExport(exported: unknown): { metadata: unknown; value: unknown } {
  if (
    typeof exported !== "object" ||
    exported === null ||
    !Object.hasOwn(exported, "metadata") ||
    !Object.hasOwn(exported, "value")
  )
    throw new FrameError(
      "contract_mismatch",
      "point export requires metadata and a value",
    );
  return exported as { metadata: unknown; value: unknown };
}

// Prepared values live under their original execution until their own lifetime releases.
export class ExecutionResources {
  readonly plan: LocalPlan;
  readonly lifetime: Lifetime;
  readonly admission: PreparationAdmission;
  readonly view: ExecutionHandle;
  readonly unit: AdmittedUnit;
  readonly #providers = new Set<Lifetime>();
  readonly #fingerprint: string;
  readonly #reservation: string;
  readonly #outbox: ProofOutbox;
  #owned?: UnitResource;
  readonly #objects = new Map<string, OwnedObject>();
  readonly #preparation = new ControlOperation<ExecutionHandle>();
  #ready?: ReadySubmission;
  #forget?: (execution: ExecutionResources) => void;

  constructor(
    plan: LocalPlan,
    executions: ReadonlyMap<string, ExecutionResources>,
    outbox: ProofOutbox,
    forget: (execution: ExecutionResources) => void,
  ) {
    this.plan = plan;
    this.#fingerprint = canonicalJSON(plan);
    this.#inspectImports(plan.unit, executions);
    this.unit = plan.unit;
    this.#reservation = `execution:${plan.execution.id}`;
    outbox.reserve(this.#reservation);
    this.#outbox = outbox;
    this.#forget = forget;
    this.lifetime = new Lifetime(this.#reservation);
    this.view = executionView(plan.execution, this.#objects, this.lifetime);
    this.admission = new PreparationAdmission(plan, this.lifetime, (decision) =>
      this.#settleAdmission(decision),
    );
  }

  #inspectImports(
    unit: PlannedUnit,
    executions: ReadonlyMap<string, ExecutionResources>,
  ): asserts unit is AdmittedUnit {
    const slots = new Set<string>();
    for (const { slot, local, remote, absent } of unit.imports) {
      if (slots.has(slot))
        throw new FrameError("invalid_plan", "import slot was approved twice");
      slots.add(slot);
      if ([local, remote, absent].filter(Boolean).length !== 1)
        throw new FrameError(
          "invalid_plan",
          "import slot requires exactly one approved source",
        );
      if (remote && remote.source.contract.mode !== "portable")
        throw new FrameError(
          "contract_mismatch",
          "remote import requires a portable contract",
        );
      if (!local) continue;
      if (local.instanceId === this.plan.execution.id)
        throw new FrameError(
          "invalid_plan",
          "approved unit has a dependency cycle",
        );
      const execution = executions.get(local.instanceId);
      const provider = execution && execution.#owned;
      if (
        !provider?.unit.exports.some(
          (entry) =>
            entry.name === local.name &&
            sameContract(entry.contract, local.contract),
        )
      )
        throw new FrameError(
          "invalid_plan",
          "local import does not identify an exact planned export",
        );
      this.#providers.add(provider.lifetime);
    }
  }

  verify(plan: LocalPlan): void {
    if (canonicalJSON(plan) !== this.#fingerprint)
      throw new FrameError(
        "stale_binding",
        "execution identity cannot be relabeled or restarted",
      );
  }

  get prepared(): boolean {
    return this.#ready !== undefined;
  }

  prepare(
    channel: ControlChannel,
    work: () => Promise<ExecutionHandle>,
  ): Promise<ExecutionHandle> {
    return this.#preparation.run(channel, work);
  }

  get instance(): UnitResource {
    if (!this.#owned)
      throw new FrameError(
        "permission_denied",
        "execution has not acquired its instance",
      );
    return this.#owned;
  }

  verifyDefinition(definition: Unit): void {
    if (definition.id !== this.unit.source.unitId)
      throw new FrameError(
        "contract_mismatch",
        "module does not declare the approved unit",
      );
    checkDeclaredExports(this.unit, definition);
    checkDeclaredImports(this.unit, definition);
  }

  ownInstance(): UnitResource {
    this.lifetime.assertOpen();
    if (this.admission.pending)
      throw new FrameError(
        "invalid_plan",
        "host has not admitted this execution",
      );
    const unit = this.unit;
    const lifetime = this.lifetime.branch(`instance:${this.plan.execution.id}`);
    for (const provider of this.#providers) {
      if (provider.closing)
        throw new FrameError("stale_binding", "approved provider has exited");
      lifetime.dependsOn(provider);
    }
    this.#providers.clear();
    const owned = Object.freeze({ unit, lifetime });
    this.#owned = owned;
    return owned;
  }

  stageExports(
    definition: Unit,
    exports: Record<string, unknown>,
  ): PreparedObject[] {
    const { unit, lifetime: owner } = this.instance;
    return unit.exports.map((declared) => {
      if (!Object.hasOwn(exports, declared.name))
        throw new FrameError(
          "contract_mismatch",
          "declared export was not prepared",
        );
      const exported = exports[declared.name];
      if (declared.contract.kind === "point") {
        const { metadata, value } = pointExport(exported);
        const object = this.stageContribution(
          definition.exports[declared.name] as Point<unknown, unknown>,
          declared.name,
          value,
          owner,
        );
        return {
          object,
          metadataJson: canonicalJSON(metadata),
        };
      }
      if (declared.contract.kind === "service" && exported == null)
        throw new FrameError(
          "contract_mismatch",
          "service implementation is missing",
        );
      return {
        object: this.#retain(declared.name, declared.contract, exported, owner),
      };
    });
  }

  stageContribution<M, V>(
    point: Point<M, V>,
    key: string,
    value: V,
    owner: Lifetime,
  ): ObjectRef {
    if (value == null)
      throw new FrameError(
        "contract_mismatch",
        "point implementation is missing",
      );
    if (
      !this.unit.exports.some((item) => sameContract(item.contract, point.ref))
    )
      throw new FrameError(
        "permission_denied",
        "unit did not declare this public contribution contract",
      );
    return this.#retain(key, point.ref, value, owner);
  }

  #retain(
    name: string,
    contract: ContractRef,
    value: unknown,
    lifetime: Lifetime,
  ): ObjectRef {
    lifetime.assertOpen();
    if (!name || this.#objects.has(name))
      throw new FrameError(
        "invalid_plan",
        "export name is empty or already prepared",
      );
    const reference = captureProtocol("ObjectRef", {
      export: { instanceId: this.plan.execution.id, name, contract },
      objectId: crypto.randomUUID(),
    });
    this.#objects.set(name, { reference, value, lifetime });
    return reference;
  }

  objectNamed(name: string): ObjectResource | undefined {
    return this.#objects.get(name);
  }

  finishPreparation(objects: PreparedObject[]): void {
    this.lifetime.assertOpen();
    if (this.#ready)
      throw new FrameError(
        "invalid_plan",
        "execution has already prepared its report",
      );
    this.#ready = new ReadySubmission(
      captureProtocol("ReadyReport", {
        operationId: crypto.randomUUID(),
        authority: this.plan.authority,
        realm: this.plan.realm,
        execution: this.plan.execution,
        objects,
      }),
      this.lifetime,
    );
  }

  async submitReady(channel: ControlChannel): Promise<ExecutionHandle> {
    this.lifetime.assertOpen();
    if (!this.#ready)
      throw new FrameError("invalid_plan", "execution has no prepared report");
    await this.#ready.submit(channel);
    this.lifetime.assertOpen();
    return this.view;
  }

  forgetReleasedObject(reference: ObjectRef): void {
    const object = this.#objects.get(reference.export.name);
    if (object?.reference !== reference) return;
    if (object.lifetime.exit?.outcome.status !== "released")
      throw new FrameError(
        "close_unconfirmed",
        "object owner has not confirmed release",
      );
    object.value = undefined;
    this.#objects.delete(reference.export.name);
  }

  #settleAdmission(decision: PlanAdmissionDecision): void {
    switch (decision) {
      case "notAdmitted":
      case "settled":
        this.#outbox.cancelReservation(this.#reservation);
        this.#forget?.(this);
        this.#forget = undefined;
        this.lifetime.beginClose();
        return;
      case "admitted":
      case "cleanupRequired":
        this.#forget = undefined;
        this.#observeExit();
        if (decision === "cleanupRequired") this.lifetime.beginClose();
        return;
      default:
        throw new FrameError(
          "outcome_unknown",
          "host has not settled the original preparation admission",
        );
    }
  }

  #observeExit(): void {
    this.lifetime.observeExit((outcome) => {
      if (outcome.status !== "released") return;
      this.#outbox.record(
        this.#reservation,
        captureProtocol("CloseProof", {
          closeId: outcome.closeId,
          authority: this.plan.authority,
          realm: this.plan.realm,
          execution: this.plan.execution,
          scopeId: this.plan.scopeId,
          scopeGeneration: this.plan.scopeGeneration,
          scopeKind: "execution",
          instances: [this.plan.execution.id],
          status: "released",
        }),
      );
      for (const object of this.#objects.values())
        this.forgetReleasedObject(object.reference);
      this.#owned = undefined;
      this.#providers.clear();
      this.#ready = undefined;
    });
  }
}
