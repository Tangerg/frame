import { Point, type ContractRef, type Lifetime } from "@frame/sdk";
import { connectRealm, type RealmSession, type RealmTransport, select, type Use } from "@frame/runtime/browser";
import { compareJSONNumbers } from "@frame/sdk/json";
import type { ExitScope } from "@frame/runtime/protocol";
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

export class PreviewSession {
  readonly #server: DocumentServer;
  readonly #session: RealmSession;
  readonly #point: Point<PreviewMetadata, Preview>;
  readonly #previews: SerialActions;
  #credentials: Credentials;
  #owner?: ExitScope;
  #preview?: Use;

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
        throw new Error("The preview must not import a remote plugin.");
      },
    });
  }

  get realm(): string {
    return this.#credentials.realm;
  }

  get description(): string {
    switch (this.#session.connection) {
      case "connected":
        return "Connected";
      case "paused":
        return "Connection lost. Choose Reconnect.";
      case "cleanupOnly":
      case "closed":
        return "This page can only release its preview. Choose Release preview.";
    }
  }

  async activate(signal: AbortSignal): Promise<void> {
    this.#owner = await this.#server.request("activatePreview", { token: this.#credentials.token }, signal);
  }

  async reconnect(signal: AbortSignal): Promise<void> {
    await this.#session.reconnect(await this.#resumeTransport(signal));
    signal.throwIfAborted();
    if (this.#session.connection === "connected") await this.activate(signal);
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

  async #releasePreview(): Promise<void> {
    if (!this.#preview) return;
    const outcome = await this.#preview.close();
    if (outcome.status !== "released") throw new Error("The previous preview did not end. Choose Release preview.");
    await this.#session.flushProofs();
    this.#preview = undefined;
  }

  async #mount(document: Converted, target: HTMLElement, current: () => boolean, signal: AbortSignal): Promise<void> {
    if (!current()) return;
    if (this.#session.connection !== "connected") throw new Error(this.description);
    const owner = this.#owner;
    if (!owner) throw new Error("The preview is not ready. Choose Reconnect.");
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
    if (!choice.publicationIds.length) throw new Error("No plugin offers an HTML preview.");
    const use = await this.#session.acquire({ owner, reads: snapshot.reads, selections: [choice] });
    this.#preview = use;
    try {
      signal.throwIfAborted();
      const theme = await this.#server.request("theme", undefined, signal);
      signal.throwIfAborted();
      await use.with(use.objects[0]!, this.#point, (preview) => {
        if (current()) preview.mount(target, document, theme.css, use.lifetime);
      });
      if (!current()) await this.#releasePreview();
    } catch (error) {
      try {
        await this.#releasePreview();
      } catch (cleanup) {
        throw new AggregateError([error, cleanup], "The preview failed and did not end. Choose Release preview.");
      }
      throw error;
    }
  }
}
