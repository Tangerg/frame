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
import { sameObject } from "./identity.js";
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

type ImportSlot = Pick<Import, "slot" | "contract">;

// Admission settles which optional wire member each kind carries, so later
// readers branch on kind alone.
export type AdmittedImport =
  | (ImportSlot & { readonly kind: "local"; readonly local: LocalExport })
  | (ImportSlot & { readonly kind: "remote"; readonly remote: RemoteImport })
  | (ImportSlot & { readonly kind: "absent" });

export type RemoteImportBinding = Extract<AdmittedImport, { kind: "remote" }>;

export interface AdmittedUnit extends Omit<PlannedUnit, "imports"> {
  readonly imports: readonly AdmittedImport[];
}

function admitImport(binding: Import): AdmittedImport {
  const { slot, contract } = binding;
  switch (binding.kind) {
    case "local": {
      const local = binding.local;
      if (!local || binding.remote || !sameContract(contract, local.contract))
        throw new FrameError(
          "contract_mismatch",
          "local import differs from its approved contract",
        );
      return Object.freeze({ slot, contract, kind: "local", local });
    }
    case "remote": {
      const remote = binding.remote;
      if (
        !remote ||
        binding.local ||
        contract.mode !== "portable" ||
        !sameContract(remote.source.contract, contract)
      )
        throw new FrameError(
          "contract_mismatch",
          "remote import requires an exact portable binding",
        );
      return Object.freeze({ slot, contract, kind: "remote", remote });
    }
    case "absent":
      if (binding.local || binding.remote)
        throw new FrameError("invalid_plan", "invalid import kind");
      return Object.freeze({ slot, contract, kind: "absent" });
    default:
      throw new FrameError("invalid_plan", "invalid import kind");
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

// Realm indexes only project these resources. Preparation, publication staging,
// and release all enter through the original execution's transitions.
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
  readonly #instanceIndex: Map<string, UnitResource>;
  readonly #objectIndex: Map<string, ObjectResource>;
  #owned?: UnitResource;
  readonly #objects = new Map<string, OwnedObject>();
  readonly #preparation = new ControlOperation<ExecutionHandle>();
  #ready?: ReadySubmission;
  #forget?: (execution: ExecutionResources) => void;

  constructor(
    plan: LocalPlan,
    instances: Map<string, UnitResource>,
    objects: Map<string, ObjectResource>,
    outbox: ProofOutbox,
    forget: (execution: ExecutionResources) => void,
  ) {
    this.plan = plan;
    this.#fingerprint = canonicalJSON(plan);
    const slots = new Set<string>();
    const imports = plan.unit.imports.map((binding) => {
      if (slots.has(binding.slot))
        throw new FrameError("invalid_plan", "import slot was approved twice");
      slots.add(binding.slot);
      const admitted = admitImport(binding);
      if (admitted.kind === "local") {
        const { instanceId, name } = admitted.local;
        if (instanceId === plan.unit.instance.id)
          throw new FrameError(
            "invalid_plan",
            "approved unit has a dependency cycle",
          );
        const provider = instances.get(instanceId);
        if (
          !provider?.unit.exports.some(
            (entry) =>
              entry.name === name &&
              sameContract(entry.contract, admitted.contract),
          )
        )
          throw new FrameError(
            "invalid_plan",
            "local import does not identify an exact planned export",
          );
        this.#providers.add(provider.lifetime);
      }
      return admitted;
    });
    this.unit = Object.freeze({
      ...plan.unit,
      imports: Object.freeze(imports),
    });
    this.#instanceIndex = instances;
    this.#objectIndex = objects;
    this.#assertUnownedInstance();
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
    if (definition.id !== this.unit.instance.source.unitId)
      throw new FrameError(
        "contract_mismatch",
        "module does not declare the approved unit",
      );
    checkDeclaredExports(this.unit, definition);
  }

  #assertUnownedInstance(): void {
    if (this.#instanceIndex.has(this.unit.instance.id))
      throw new FrameError(
        "invalid_plan",
        "a different execution already owns this instance",
      );
  }

  ownInstance(): UnitResource {
    this.lifetime.assertOpen();
    if (this.admission.pending)
      throw new FrameError(
        "invalid_plan",
        "host has not admitted this execution",
      );
    // Admission can yield while a competing execution or an original provider closes.
    this.#assertUnownedInstance();
    const unit = this.unit;
    const lifetime = this.lifetime.branch(`instance:${unit.instance.id}`);
    for (const provider of this.#providers) {
      if (provider.closing)
        throw new FrameError("stale_binding", "approved provider has exited");
      lifetime.dependsOn(provider);
    }
    this.#providers.clear();
    const owned = Object.freeze({ unit, lifetime });
    this.#instanceIndex.set(unit.instance.id, owned);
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
          object: object.reference,
          metadataJson: canonicalJSON(metadata),
        };
      }
      if (declared.contract.kind === "service" && exported == null)
        throw new FrameError(
          "contract_mismatch",
          "service implementation is missing",
        );
      const reference = captureProtocol("ObjectRef", {
        export: {
          instanceId: unit.instance.id,
          name: declared.name,
          contract: declared.contract,
        },
        objectId: crypto.randomUUID(),
      });
      this.#retain(reference, exported, owner);
      return { object: reference };
    });
  }

  stageContribution<M, V>(
    point: Point<M, V>,
    key: string,
    value: V,
    owner: Lifetime,
  ): ObjectResource {
    owner.assertOpen();
    if (value == null)
      throw new FrameError(
        "contract_mismatch",
        "point implementation is missing",
      );
    const { instance, exports } = this.unit;
    if (!exports.some((item) => sameContract(item.contract, point.ref)))
      throw new FrameError(
        "permission_denied",
        "unit did not declare this public contribution contract",
      );
    if (
      !key ||
      [...this.#objects.values()].some(
        (item) => item.reference.export.name === key,
      )
    )
      throw new FrameError(
        "invalid_plan",
        "contribution key is empty or already prepared",
      );
    const reference: ObjectRef = captureProtocol("ObjectRef", {
      export: { instanceId: instance.id, name: key, contract: point.ref },
      objectId: crypto.randomUUID(),
    });
    return this.#retain(reference, value, owner);
  }

  #retain(
    reference: ObjectRef,
    value: unknown,
    lifetime: Lifetime,
  ): ObjectResource {
    lifetime.assertOpen();
    const object = { reference, value, lifetime };
    this.#objects.set(reference.objectId, object);
    this.#objectIndex.set(reference.objectId, object);
    return object;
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
    const object = this.#objects.get(reference.objectId);
    if (!object) return;
    if (!sameObject(object.reference, reference))
      throw new FrameError(
        "permission_denied",
        "object identity changed before release",
      );
    if (object.lifetime.exit?.outcome.status !== "released")
      throw new FrameError(
        "close_unconfirmed",
        "object owner has not confirmed release",
      );
    object.value = undefined;
    this.#objects.delete(reference.objectId);
    this.#objectIndex.delete(reference.objectId);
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
          proofId: crypto.randomUUID(),
          authority: this.plan.authority,
          realm: this.plan.realm,
          execution: this.plan.execution,
          scopeId: this.plan.scopeId,
          scopeGeneration: this.plan.scopeGeneration,
          scopeKind: "execution",
          instances: [this.unit.instance.id],
          status: "released",
        }),
      );
      for (const object of this.#objects.values())
        this.forgetReleasedObject(object.reference);
      if (this.#owned) this.#instanceIndex.delete(this.unit.instance.id);
      this.#owned = undefined;
      this.#providers.clear();
      this.#ready = undefined;
    });
  }
}
