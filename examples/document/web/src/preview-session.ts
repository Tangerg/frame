import { FrameError, Point, type Lifetime } from "@frame/sdk";
import {
  connectRealm,
  type RealmSession,
  isControlRefusal,
  select,
  type Use,
} from "@frame/sdk/browser";
import { compareJSONNumbers } from "@frame/sdk/json";
import type {
  AcquireRequest,
  ContractRef,
  Execution,
  Snapshot,
} from "@frame/sdk/protocol";
import {
  decodeWireValue,
  type Converted,
  type Credentials,
  type PreviewMetadata,
} from "./api.generated.ts";
import { DocumentServer } from "./document-server.ts";
import { SerialActions } from "./serial-actions.ts";

const maximumPreviewModuleBytes = 1024 * 1024;
const proofCapacity = 512;
const pollIntervalMilliseconds = 100;
const preparationCapacity = 1;
const selectionRule = "documents.html-preview-priority/1";
const previewFormat = "html";
const previewInactive =
  "preview activation has not completed; reconnect its Realm";

interface Preview {
  mount(
    element: HTMLElement,
    document: Converted,
    theme: string,
    owner: Lifetime,
  ): void;
}

type PreviewState =
  | { status: "snapshot"; id: string }
  | { status: "acquiring"; request: AcquireRequest }
  | { status: "mounted"; use: Use };
type PreviewActivation = {
  readonly execution: Execution;
  readonly lifetime: Lifetime;
  status: "preparing" | "active";
};

export class PreviewSession {
  readonly #server: DocumentServer;
  readonly #session: RealmSession;
  readonly #point: Point<PreviewMetadata, Preview>;
  readonly #previews: SerialActions;
  #credentials: Credentials;
  #activation?: PreviewActivation;
  #preview?: PreviewState;

  constructor(
    server: DocumentServer,
    credentials: Credentials,
    contract: ContractRef,
    actions: Lifetime,
    report: (error: unknown) => void,
  ) {
    this.#server = server;
    this.#credentials = credentials;
    this.#point = new Point(contract);
    this.#previews = new SerialActions(actions);
    this.#session = connectRealm({
      transport: server.transport(credentials),
      modules: { maximumBytes: maximumPreviewModuleBytes },
      seal: () =>
        this.#server.request("sealRealm", { token: this.#credentials.token }),
      intervalMilliseconds: pollIntervalMilliseconds,
      preparationCapacity,
      onError: report,
      authority: credentials.authority,
      realm: credentials.realm,
      proofCapacity,
      load: (plan, owner, modules) => {
        const activation: PreviewActivation = {
          execution: plan.execution,
          lifetime: owner,
          status: "preparing",
        };
        this.#activation = activation;
        owner.observeExit((outcome) => {
          if (outcome.status === "released" && this.#activation === activation)
            this.#activation = undefined;
        });
        return modules.load(plan, owner);
      },
      remote: async () => {
        throw new Error("this consumer has no remote import contract");
      },
    });
  }

  get description(): string {
    const credentials = this.#credentials;
    return `Realm ${credentials.realm.id.slice(0, 12)} / Host epoch ${credentials.authority.epoch}`;
  }

  async activate(signal: AbortSignal): Promise<void> {
    this.#assertConnected();
    // Host activation joins the original instance after a lost reply.
    await this.#server.request("activatePreview", this.#credentials, signal);
    signal.throwIfAborted();
    const activation = this.#activation;
    if (!activation || activation.lifetime.closing)
      throw new Error(previewInactive);
    activation.status = "active";
  }

  async reconnect(signal: AbortSignal): Promise<string> {
    if (this.#session.connection === "closed")
      throw new Error("reload this page before opening another Realm");
    await this.#resumeControl(signal);
    if (this.#session.connection === "connected") {
      await this.#previews.run(() => this.#recover());
      await this.activate(signal);
    }
    return `Original Realm: ${this.#session.connection}`;
  }

  async #resumeControl(signal?: AbortSignal): Promise<void> {
    const original = this.#credentials;
    const credentials = await this.#server.request(
      "resumeRealm",
      { realm: original.realm, resumeToken: original.resumeToken },
      signal,
    );
    signal?.throwIfAborted();
    this.#credentials = credentials;
    await this.#session.reconnect(this.#server.transport(credentials));
    signal?.throwIfAborted();
  }

  mount(
    document: Converted,
    target: HTMLElement,
    current: () => boolean,
  ): Promise<void> {
    return this.#previews.run((signal) =>
      this.#mount(document, target, current, signal),
    );
  }

  async close(): Promise<void> {
    // Action admission stays sealed. A close retry refreshes only the original
    // Realm's cleanup channel, including after Host credential rotation.
    if (this.#session.connection === "closed") await this.#resumeControl();
    try {
      await this.#session.close();
    } catch (cause) {
      throw new Error("original preview session release did not complete", {
        cause,
      });
    }
  }

  #assertConnected(): void {
    if (this.#session.connection !== "connected")
      throw new Error("connect the original Realm before using its preview");
  }

  #activatedExecution(): Execution {
    const activation = this.#activation;
    if (activation?.status !== "active" || activation.lifetime.closing)
      throw new Error(previewInactive);
    return activation.execution;
  }

  async #capture(): Promise<Snapshot> {
    const operationId = crypto.randomUUID();
    this.#preview = { status: "snapshot", id: operationId };
    try {
      const snapshot = await this.#session.snapshot({
        operationId,
        points: [this.#point.ref.name],
      });
      if (snapshot.id !== operationId)
        throw new FrameError(
          "outcome_unknown",
          "preview capture returned another snapshot identity",
        );
      return snapshot;
    } catch (error) {
      // A fresh ID has no earlier dispatch that could still own a lease.
      if (isControlRefusal(error)) this.#preview = undefined;
      throw error;
    }
  }

  async #closeSnapshot(): Promise<void> {
    if (this.#preview?.status !== "snapshot") return;
    await this.#session.closeSnapshot(this.#preview.id);
    this.#preview = undefined;
  }

  async #closeSnapshotAfterFailure(failure: unknown): Promise<never> {
    try {
      await this.#closeSnapshot();
    } catch (cleanup) {
      throw new AggregateError(
        [failure, cleanup],
        "preview selection and cleanup failed",
      );
    }
    throw failure;
  }

  async #acquire(request: AcquireRequest): Promise<Use> {
    this.#preview = { status: "acquiring", request };
    try {
      const use = await this.#session.acquire(request);
      this.#preview = { status: "mounted", use };
      return use;
    } catch (error) {
      // An uncertain grant keeps its original operation and snapshot together.
      if (this.#session.hasPendingAcquisition(request.operationId)) throw error;
      this.#preview = { status: "snapshot", id: request.snapshotId };
      return this.#closeSnapshotAfterFailure(error);
    }
  }

  async #closeUse(): Promise<void> {
    if (this.#preview?.status !== "mounted") return;
    const outcome = await this.#preview.use.close();
    if (outcome.status !== "released")
      throw new Error("preview release is unconfirmed");
    await this.#session.flushProofs();
    this.#preview = undefined;
  }

  async #recover(): Promise<void> {
    if (this.#preview?.status === "acquiring") {
      await this.#acquire(this.#preview.request);
      return this.#closeUse();
    }
    return this.#closeSnapshot();
  }

  async #mount(
    document: Converted,
    target: HTMLElement,
    current: () => boolean,
    signal: AbortSignal,
  ): Promise<void> {
    if (!current()) return;
    this.#assertConnected();
    const execution = this.#activatedExecution();
    await this.#recover();
    await this.#closeUse();
    signal.throwIfAborted();
    const snapshot = await this.#capture();
    let choice;
    try {
      choice = select(
        snapshot,
        this.#point,
        selectionRule,
        (choices) =>
          choices
            .filter((choice) => choice.metadata.format === previewFormat)
            .sort((a, b) =>
              compareJSONNumbers(b.metadata.priority, a.metadata.priority),
            )
            .slice(0, 1),
        (value) => decodeWireValue("PreviewMetadata", value),
      );
    } catch (error) {
      return this.#closeSnapshotAfterFailure(error);
    }
    const use = await this.#acquire({
      operationId: crypto.randomUUID(),
      snapshotId: snapshot.id,
      execution,
      selections: [choice],
    });
    try {
      signal.throwIfAborted();
      const selected = snapshot.points[0]?.candidates.find(
        (candidate) => candidate.token === choice.candidates[0],
      );
      if (!selected) throw new Error("no approved preview is available");
      const theme = await this.#server.request("theme", undefined, signal);
      signal.throwIfAborted();
      const object = use.objects.find(
        (object) =>
          object.export.name === selected.source.export &&
          object.export.contract.digest === this.#point.ref.digest,
      );
      if (!object)
        throw new Error("the original Use does not own the selected preview");
      await use.with(object, this.#point, (preview) => {
        if (current()) preview.mount(target, document, theme.css, use.lifetime);
      });
      if (!current()) await this.#closeUse();
    } catch (error) {
      try {
        await this.#closeUse();
      } catch (cleanup) {
        throw new AggregateError(
          [error, cleanup],
          "preview preparation and cleanup failed",
        );
      }
      throw error;
    }
  }
}
