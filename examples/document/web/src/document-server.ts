import { Lifetime } from "@frame/sdk";
import { readResponseBytes } from "@frame/sdk/browser";
import { RealmError, type RealmTransport } from "@frame/runtime/browser";
import { parseJSON, projectNumber } from "@frame/sdk/json";
import {
  decodeWireValue,
  httpRequest,
  type APIFailure,
  type HTTPInputs,
  type HTTPOutputs,
  type Credentials,
  type PublicationView,
  type TaskView,
} from "./api.generated.ts";

const MAX_APPLICATION_RESPONSE_BYTES = 32 * 1024 * 1024;
const UNKNOWN_ANSWER = "This page does not understand the answer of the server. Build both from the same version.";

export class ApplicationFailure extends Error {
  readonly code: APIFailure["code"];
  readonly task?: TaskView;

  constructor(failure: APIFailure) {
    super(failure.error);
    this.name = "ApplicationFailure";
    this.code = failure.code;
    this.task = failure.task;
  }
}

export class DocumentServer {
  readonly #transport = new Lifetime("document HTTP transport");
  readonly #credential: () => string;
  readonly #baseURL: URL;

  constructor(baseURL: string, credential: () => string) {
    this.#baseURL = new URL(baseURL);
    this.#credential = credential;
  }

  async request<K extends keyof HTTPInputs>(
    operation: K,
    input: NoInfer<HTTPInputs[K]>,
    wait?: AbortSignal,
  ): Promise<HTTPOutputs[K]> {
    const contract = httpRequest(operation, input);
    return this.#transport.run(async (signal) => {
      const failureCode = contract.method === "GET" ? "unavailable" : "outcome_unknown";
      let response: Response;
      let value: unknown;
      try {
        response = await this.#fetch(contract.path, {
          method: contract.method,
          signal: wait ? AbortSignal.any([signal, wait]) : signal,
          headers: { "Content-Type": "application/json" },
          body: contract.body,
        });
        const text = new TextDecoder("utf-8", { fatal: true }).decode(
          await readResponseBytes(response, MAX_APPLICATION_RESPONSE_BYTES),
        );
        value = parseJSON(text);
        wait?.throwIfAborted();
      } catch (cause) {
        throw new RealmError(failureCode, `No valid answer from the server (${operation}). Check that it is running.`, {
          cause,
        });
      }
      if (!response.ok) {
        let failure;
        try {
          failure = decodeWireValue("APIFailure", value);
        } catch (cause) {
          throw new RealmError(failureCode, UNKNOWN_ANSWER, { cause });
        }
        throw new ApplicationFailure(failure);
      }
      try {
        if (response.status !== contract.status) throw new TypeError(`unexpected status ${response.status}`);
        return contract.decode(value);
      } catch (cause) {
        throw new RealmError(failureCode, UNKNOWN_ANSWER, { cause });
      }
    });
  }

  async readPublication(publication: PublicationView): Promise<Blob> {
    const expectedBytes = projectNumber(publication.bytes);
    return this.#transport.run(async (signal) => {
      const response = await this.#fetch(publication.path, { signal });
      if (response.status !== 200) {
        await response.body?.cancel();
        throw new Error(`Unable to download the file (HTTP ${response.status}).`);
      }
      const bytes = await readResponseBytes(response, expectedBytes);
      if (bytes.byteLength !== expectedBytes) throw new Error("The download is incomplete. Try again.");
      return new Blob([bytes]);
    });
  }

  #fetch(path: string, request: RequestInit): Promise<Response> {
    const url = new URL(path, this.#baseURL);
    if (url.origin !== this.#baseURL.origin) throw new TypeError("A request must stay on the origin of this page.");
    const headers = new Headers(request.headers);
    headers.set("Authorization", `Bearer ${this.#credential()}`);
    return fetch(url, { ...request, headers, redirect: "error", credentials: "omit" });
  }

  transport(session: Credentials): RealmTransport {
    return {
      endpoint: new URL("/frame/control", this.#baseURL).href,
      credential: session.token,
      maximumMessageBytes: projectNumber(session.maxMessageBytes),
    };
  }
}
