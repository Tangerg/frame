import { Lifetime } from "@frame/sdk";
import type { Converted, Credentials } from "./api.generated.ts";
import { ApplicationFailure, DocumentServer } from "./document-server.ts";
import { PreviewSession } from "./preview-session.ts";
import { SerialActions } from "./serial-actions.ts";

type ConnectionState =
  | { status: "idle" }
  | { status: "opening"; request: { operationId: string; resumeToken: string } }
  | { status: "opened"; credentials: Credentials }
  | { status: "resident"; session: PreviewSession }
  | { status: "released" };

export class PreviewConnection {
  readonly #server: DocumentServer;
  readonly #actions = new Lifetime("preview application actions");
  readonly #connections = new SerialActions(this.#actions);
  readonly #report: (error: unknown) => void;
  #state: ConnectionState = { status: "idle" };
  #closing?: Promise<void>;

  constructor(server: DocumentServer, report: (error: unknown) => void) {
    this.#server = server;
    this.#report = report;
  }

  get signal(): AbortSignal {
    return this.#actions.signal;
  }
  get closing(): boolean {
    return this.#actions.closing;
  }
  get needsRelease(): boolean {
    return this.#state.status !== "idle" && this.#state.status !== "released";
  }
  get description(): string {
    if (this.#state.status === "released") return "Preview released. Reload the page to connect again.";
    if (this.closing) return "The preview is not released yet. Choose Release preview again.";
    if (this.#state.status === "resident") return this.#state.session.description;
    return "Not connected. Choose Connect preview.";
  }

  connect(): Promise<void> {
    return this.#connections.run((signal) => this.#connect(signal));
  }

  reconnect(): Promise<void> {
    return this.#connections.run(async (signal) => {
      if (this.#state.status !== "resident") throw new Error(this.description);
      await this.#state.session.reconnect(signal);
    });
  }

  mount(document: Converted, target: HTMLElement, current: () => boolean): Promise<void> {
    if (this.#state.status !== "resident") throw new Error(this.description);
    return this.#state.session.mount(document, target, current);
  }

  async releasePreview(): Promise<void> {
    if (this.#state.status === "resident" && !this.closing) await this.#state.session.releasePreview();
  }

  /** Tells the server that the user has closed all pages except this one. */
  async forgetOtherPages(): Promise<void> {
    const open = this.#state.status === "resident" ? this.#state.session.realm : undefined;
    await this.#server.request("forgetPages", { open });
  }

  close(): Promise<void> {
    this.#closing ??= this.#close().catch((error) => {
      this.#closing = undefined;
      throw error;
    });
    return this.#closing;
  }

  async #connect(signal: AbortSignal): Promise<void> {
    const state = this.#state;
    if (state.status === "resident") return state.session.reconnect(signal);
    let credentials: Credentials;
    if (state.status === "opened") {
      credentials = state.credentials;
    } else {
      const firstOpen = state.status !== "opening";
      const request = firstOpen
        ? { operationId: crypto.randomUUID(), resumeToken: crypto.randomUUID() + crypto.randomUUID() }
        : state.request;
      this.#state = { status: "opening", request };
      try {
        credentials = await this.#server.request("openRealm", request, signal);
      } catch (error) {
        if (firstOpen && error instanceof ApplicationFailure && error.code === "unauthenticated") {
          this.#state = { status: "idle" };
        }
        throw error;
      }
      signal.throwIfAborted();
      this.#state = { status: "opened", credentials };
    }
    const contracts = await this.#server.request("contracts", undefined, signal);
    signal.throwIfAborted();
    const session = new PreviewSession(this.#server, credentials, contracts.previews, this.#actions, this.#report);
    this.#state = { status: "resident", session };
    await session.activate(signal);
  }

  async #close(): Promise<void> {
    const actions = this.#actions.beginClose();
    const state = this.#state;
    try {
      await (state.status === "resident" ? state.session.close() : this.#seal(state));
    } finally {
      await actions.wait();
    }
    await this.#server.request("recover", {});
    this.#state = { status: "released" };
  }

  async #seal(state: Exclude<ConnectionState, { status: "resident" }>): Promise<void> {
    switch (state.status) {
      case "opening": {
        const credentials = await this.#server.request("openRealm", state.request);
        await this.#server.request("sealRealm", { token: credentials.token });
        return;
      }
      case "opened": {
        const credentials = await this.#server.request("resumeRealm", {
          realm: state.credentials.realm,
          resumeToken: state.credentials.resumeToken,
        });
        await this.#server.request("sealRealm", { token: credentials.token });
        return;
      }
      case "idle":
      case "released":
        return;
    }
  }
}
