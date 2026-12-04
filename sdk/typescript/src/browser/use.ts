import {
  FrameError,
  sameContract,
  type Awaitable,
  type CloseOutcome,
  type Contract,
  type Lifetime,
} from "../index.js";
import { canonicalJSON } from "../json.js";
import type {
  AcquireRequest,
  Execution,
  ObjectRef,
  UseGrant,
} from "../protocol.generated.js";
import type { ObjectResource } from "./execution.js";
import { exportKey, sameExecution, sameObject } from "./identity.js";
import {
  ControlOperation,
  isControlRefusal,
  type ControlChannel,
} from "./control.js";

export interface Use {
  readonly id: string;
  readonly objects: readonly ObjectRef[];
  readonly lifetime: Lifetime;
  with<T, R>(
    reference: ObjectRef,
    contract: Contract<T>,
    work: (value: T, signal: AbortSignal) => Awaitable<R>,
  ): Promise<R>;
  close(signal?: AbortSignal): Promise<CloseOutcome>;
  wait(signal?: AbortSignal): Promise<CloseOutcome>;
}

function useView(
  grant: UseGrant,
  owner: Lifetime,
  objects: ReadonlyMap<string, ObjectResource>,
  admission: () => void,
): Use {
  let admit: (() => void) | undefined = admission;
  owner.observeExit((outcome) => {
    if (outcome.status === "released") admit = undefined;
  });
  return Object.freeze({
    id: grant.id,
    objects: grant.objects,
    lifetime: owner,
    with: <T, R>(
      reference: ObjectRef,
      contract: Contract<T>,
      work: (value: T, signal: AbortSignal) => Awaitable<R>,
    ) => {
      owner.assertOpen();
      admit!();
      const object = objects.get(exportKey(reference.export));
      if (
        !object ||
        !sameObject(reference, object.reference) ||
        !sameContract(contract.ref, object.reference.export.contract)
      )
        throw new FrameError(
          "permission_denied",
          "value is outside this use grant",
        );
      return owner.run((signal) => work(object.value as T, signal));
    },
    close: (signal?: AbortSignal) => owner.close(signal),
    wait: (signal?: AbortSignal) => owner.wait(signal),
  });
}

// Both acquisition entrances observe one original operation. A terminal owner
// remains here until its proof is acknowledged; historical receipts alone never
// authorize another materialization after that bounded record is discarded.
export class UseAdmission {
  readonly operationId: string;
  readonly parentUseId: string | undefined;
  readonly execution: Execution;
  readonly lifetime: Lifetime;
  readonly reservation: string;
  #request?: AcquireRequest;
  #requestDispatched = false;
  #grant?: UseGrant;
  #use?: Use;
  readonly #operation = new ControlOperation<Use>();

  constructor(
    identity: Pick<AcquireRequest, "operationId" | "parentUseId" | "execution">,
    lifetime: Lifetime,
    reservation: string,
  ) {
    this.operationId = identity.operationId;
    this.parentUseId = identity.parentUseId;
    this.execution = identity.execution;
    this.lifetime = lifetime;
    this.reservation = reservation;
  }

  get use(): Use | undefined {
    return this.#use;
  }

  get grant(): UseGrant | undefined {
    return this.#grant;
  }

  get hasRequest(): boolean {
    return this.#request !== undefined;
  }

  verifyIdentity(
    identity: Pick<AcquireRequest, "operationId" | "parentUseId" | "execution">,
  ): void {
    if (
      identity.operationId !== this.operationId ||
      identity.parentUseId !== this.parentUseId ||
      !sameExecution(identity.execution, this.execution)
    )
      throw new FrameError(
        "permission_denied",
        "use operation cannot change its original owner",
      );
  }

  bindRequest(request: AcquireRequest): void {
    this.verifyIdentity(request);
    if (
      this.#request &&
      canonicalJSON(this.#request) !== canonicalJSON(request)
    )
      throw new FrameError(
        "invalid_plan",
        "admission operation cannot be relabeled",
      );
    this.#request = request;
  }

  async requestGrant(channel: ControlChannel): Promise<UseGrant> {
    if (!this.#request)
      throw new FrameError("invalid_plan", "acquisition request is required");
    const previouslyDispatched = this.#requestDispatched;
    this.#requestDispatched = true;
    try {
      const request = this.#request;
      return await channel.acquire(
        (control, signal) => control.acquire(request, signal),
        this.lifetime.signal,
      );
    } catch (error) {
      // A later refusal cannot disprove an earlier acceptance whose ACK was lost.
      if (!previouslyDispatched && isControlRefusal(error))
        this.lifetime.beginClose();
      throw error;
    }
  }

  verifyGrant(grant: UseGrant): void {
    this.verifyIdentity(grant);
    if (this.#grant && canonicalJSON(this.#grant) !== canonicalJSON(grant))
      throw new FrameError(
        "permission_denied",
        "use identity cannot be relabeled",
      );
  }

  rememberGrant(grant: UseGrant): void {
    this.verifyGrant(grant);
    this.#grant ??= grant;
  }

  materialize(
    grant: UseGrant,
    objects: ReadonlyMap<string, ObjectResource>,
    admit: () => void,
  ): Use {
    if (this.#use)
      throw new FrameError("invalid_plan", "use is already materialized");
    this.rememberGrant(grant);
    this.#use = useView(grant, this.lifetime, objects, admit);
    return this.#use;
  }

  resolve(channel: ControlChannel, work: () => Promise<Use>): Promise<Use> {
    return this.#operation.run(channel, () =>
      this.#use ? Promise.resolve(this.#use) : this.lifetime.run(work),
    );
  }
}
