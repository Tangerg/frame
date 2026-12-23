import { Point, type ContractRef, type Lifetime } from "@frame/sdk";
import {
  connectRealm,
  isControlRefusal,
  type RealmSession,
  type RealmTransport,
  select,
  type Use,
} from "@frame/runtime/browser";
import { compareJSONNumbers } from "@frame/sdk/json";
import type { AcquireRequest, ExitScope } from "@frame/runtime/protocol";
import { decodeWireValue, type Converted, type Credentials, type PreviewMetadata } from "./api.generated.ts";
import { DocumentServer } from "./document-server.ts";
import { SerialActions } from "./serial-actions.ts";

const maximumPreviewModuleBytes = 1024 * 1024;
const proofCapacity = 512;
const preparationCapacity = 1;
const selectionRule = "documents.html-preview-priority/1";
const previewFormat = "html";

interface Preview {
  mount(element: HTMLElement, document: Converted, theme: string, owner: Lifetime): void;
}

type PreviewState = { status: "acquiring"; request: AcquireRequest } | { status: "mounted"; use: Use };

export class PreviewSession {
  readonly #server: DocumentServer;
  readonly #session: RealmSession;
  readonly #point: Point<PreviewMetadata, Preview>;
  readonly #previews: SerialActions;
  #credentials: Credentials;
  // The execution that the Host named as the owner of every Use of the preview.
  #owner?: ExitScope;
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
      proofCapacity,
      remote: async () => {
        throw new Error("this consumer has no remote import contract");
      },
    });
  }

  get description(): string {
    return `Realm ${this.#credentials.realm.slice(0, 12)}`;
  }

  async activate(signal: AbortSignal): Promise<void> {
    // Host activation joins the original execution after a lost reply.
    this.#owner = await this.#server.request("activatePreview", { token: this.#credentials.token }, signal);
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

  close(): Promise<void> {
    return this.#session.close();
  }

  async #acquire(request: AcquireRequest): Promise<Use> {
    this.#preview = { status: "acquiring", request };
    try {
      const use = await this.#session.acquire(request);
      this.#preview = { status: "mounted", use };
      return use;
    } catch (error) {
      // Any other failure leaves open whether the Host has acquired it.
      if (isControlRefusal(error)) this.#preview = undefined;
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

  /** Asks again about an unanswered acquisition, whose Use nobody would close otherwise. */
  async #recover(): Promise<void> {
    if (this.#preview?.status !== "acquiring") return;
    try {
      await this.#acquire(this.#preview.request);
    } catch (error) {
      if (this.#preview) throw error;
    }
    await this.#closeUse();
  }

  async #releasePreview(): Promise<void> {
    await this.#recover();
    await this.#closeUse();
  }

  async #mount(document: Converted, target: HTMLElement, current: () => boolean, signal: AbortSignal): Promise<void> {
    if (!current()) return;
    if (this.#session.connection !== "connected")
      throw new Error("connect the original Realm before using its preview");
    const owner = this.#owner;
    if (!owner) throw new Error("preview activation has not completed; reconnect its Realm");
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
    if (!choice.publicationIds.length) throw new Error("no approved preview is available");
    const use = await this.#acquire({
      operationId: crypto.randomUUID(),
      owner,
      reads: snapshot.reads,
      selections: [choice],
    });
    try {
      signal.throwIfAborted();
      const theme = await this.#server.request("theme", undefined, signal);
      signal.throwIfAborted();
      await use.with(use.objects[0]!, this.#point, (preview) => {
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
