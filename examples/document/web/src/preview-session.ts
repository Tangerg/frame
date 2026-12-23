import { Point, type ContractRef, type Lifetime } from "@frame/sdk";
import { connectRealm, type RealmSession, type RealmTransport, select, type Use } from "@frame/runtime/browser";
import { compareJSONNumbers } from "@frame/sdk/json";
import type { AcquireRequest, Execution } from "@frame/runtime/protocol";
import { decodeWireValue, type Converted, type Credentials, type PreviewMetadata } from "./api.generated.ts";
import { DocumentServer } from "./document-server.ts";
import { SerialActions } from "./serial-actions.ts";

const maximumPreviewModuleBytes = 1024 * 1024;
const proofCapacity = 512;
const preparationCapacity = 1;
const selectionRule = "documents.html-preview-priority/1";
const previewFormat = "html";
const previewInactive = "preview activation has not completed; reconnect its Realm";

interface Preview {
  mount(element: HTMLElement, document: Converted, theme: string, owner: Lifetime): void;
}

type PreviewState = { status: "acquiring"; request: AcquireRequest } | { status: "mounted"; use: Use };
type PreviewActivation = { readonly execution: Execution; readonly lifetime: Lifetime; status: "preparing" | "active" };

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
      resume: () => this.#resumeTransport(),
      seal: () => this.#server.request("sealRealm", { token: this.#credentials.token }),
      preparationCapacity,
      onError: report,
      authority: credentials.authority,
      realm: credentials.realm,
      proofCapacity,
      load: (plan, owner, modules) => {
        const activation: PreviewActivation = { execution: plan.execution, lifetime: owner, status: "preparing" };
        this.#activation = activation;
        owner.observeExit((outcome) => {
          if (outcome.status === "released" && this.#activation === activation) this.#activation = undefined;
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
    return `Realm ${credentials.realm.slice(0, 12)} / Host epoch ${credentials.authority.epoch}`;
  }

  async activate(signal: AbortSignal): Promise<void> {
    this.#assertConnected();
    // Host activation joins the original instance after a lost reply.
    await this.#server.request("activatePreview", this.#credentials, signal);
    signal.throwIfAborted();
    const activation = this.#activation;
    if (!activation || activation.lifetime.closing) throw new Error(previewInactive);
    activation.status = "active";
  }

  async reconnect(signal: AbortSignal): Promise<string> {
    if (this.#session.connection === "closed") throw new Error("reload this page before opening another Realm");
    await this.#session.reconnect(await this.#resumeTransport(signal));
    signal.throwIfAborted();
    if (this.#session.connection === "connected") {
      await this.#previews.run(() => this.#recover());
      await this.activate(signal);
    }
    return `Original Realm: ${this.#session.connection}`;
  }

  async #resumeTransport(signal?: AbortSignal): Promise<RealmTransport> {
    const original = this.#credentials;
    const credentials = await this.#server.request(
      "resumeRealm",
      { realm: original.realm, resumeToken: original.resumeToken },
      signal,
    );
    signal?.throwIfAborted();
    this.#credentials = credentials;
    return this.#server.transport(credentials);
  }

  mount(document: Converted, target: HTMLElement, current: () => boolean): Promise<void> {
    return this.#previews.run((signal) => this.#mount(document, target, current, signal));
  }

  releasePreview(): Promise<void> {
    return this.#previews.run(() => this.#releasePreview());
  }

  async close(): Promise<void> {
    try {
      await this.#session.close();
    } catch (cause) {
      throw new Error("original preview session release did not complete", { cause });
    }
  }

  #assertConnected(): void {
    if (this.#session.connection !== "connected")
      throw new Error("connect the original Realm before using its preview");
  }

  #activatedExecution(): Execution {
    const activation = this.#activation;
    if (activation?.status !== "active" || activation.lifetime.closing) throw new Error(previewInactive);
    return activation.execution;
  }

  async #acquire(request: AcquireRequest): Promise<Use> {
    this.#preview = { status: "acquiring", request };
    try {
      const use = await this.#session.acquire(request);
      this.#preview = { status: "mounted", use };
      return use;
    } catch (error) {
      // Only an uncertain grant keeps its original operation.
      if (!this.#session.hasPendingAcquisition(request.operationId)) this.#preview = undefined;
      throw error;
    }
  }

  async #closeUse(): Promise<void> {
    if (this.#preview?.status !== "mounted") return;
    const outcome = await this.#preview.use.close();
    if (outcome.status !== "released") throw new Error("preview release is unconfirmed");
    await this.#session.flushProofs();
    this.#preview = undefined;
  }

  async #recover(): Promise<void> {
    if (this.#preview?.status !== "acquiring") return;
    await this.#acquire(this.#preview.request);
    await this.#closeUse();
  }

  async #releasePreview(): Promise<void> {
    await this.#recover();
    await this.#closeUse();
  }

  async #mount(document: Converted, target: HTMLElement, current: () => boolean, signal: AbortSignal): Promise<void> {
    if (!current()) return;
    this.#assertConnected();
    const execution = this.#activatedExecution();
    await this.#releasePreview();
    signal.throwIfAborted();
    if (!current()) return;
    const snapshot = await this.#session.snapshot([this.#point.ref], signal);
    if (!current()) return;
    const choice = select(
      snapshot,
      this.#point,
      selectionRule,
      (choices) =>
        choices
          .filter((choice) => choice.metadata.format === previewFormat)
          .sort((a, b) => compareJSONNumbers(b.metadata.priority, a.metadata.priority))
          .slice(0, 1),
      (value) => decodeWireValue("PreviewMetadata", value),
    );
    const use = await this.#acquire({
      operationId: crypto.randomUUID(),
      execution,
      reads: snapshot.reads,
      selections: [choice],
    });
    try {
      signal.throwIfAborted();
      const selected = snapshot.candidates.find((candidate) => candidate.publicationId === choice.publicationIds[0]);
      if (!selected) throw new Error("no approved preview is available");
      const theme = await this.#server.request("theme", undefined, signal);
      signal.throwIfAborted();
      const object = use.objects.find(
        (object) =>
          object.export.name === selected.source.export && object.export.contract.digest === this.#point.ref.digest,
      );
      if (!object) throw new Error("the original Use does not own the selected preview");
      await use.with(object, this.#point, (preview) => {
        if (current()) preview.mount(target, document, theme.css, use.lifetime);
      });
      if (!current()) await this.#closeUse();
    } catch (error) {
      try {
        await this.#closeUse();
      } catch (cleanup) {
        throw new AggregateError([error, cleanup], "preview preparation and cleanup failed");
      }
      throw error;
    }
  }
}
