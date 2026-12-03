import { FrameError, Lifetime } from "@frame/sdk";
import { HTTPControl, readResponseBytes } from "@frame/sdk/browser";
import { parseJSON, projectNumber, stringifyJSON } from "@frame/sdk/json";
import {
  decodeHTTPOutput,
  decodeWireValue,
  httpOperations,
  httpRequestPath,
  type HTTPInputs,
  type HTTPOutputs,
  type Credentials,
  type PublicationView,
  type WireValues,
} from "./api.generated.ts";

const maximumApplicationResponseBytes = 32 * 1024 * 1024;

export class ApplicationFailure extends Error {
  readonly code: WireValues["APIFailure"]["code"];

  constructor(failure: WireValues["APIFailure"]) {
    super(failure.error);
    this.name = "ApplicationFailure";
    this.code = failure.code;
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
    const path = httpRequestPath(operation, input);
    const contract = httpOperations[operation];
    return this.#transport.run(async (signal) => {
      const failureCode =
        contract.method === "GET" ? "unavailable" : "outcome_unknown";
      let response: Response;
      let value: unknown;
      try {
        response = await this.#fetch(path, {
          method: contract.method,
          signal: wait ? AbortSignal.any([signal, wait]) : signal,
          headers: {
            "Content-Type": "application/json",
          },
          ...(contract.method === "POST" ? { body: stringifyJSON(input) } : {}),
        });
        const text = new TextDecoder("utf-8", { fatal: true }).decode(
          await readResponseBytes(response, maximumApplicationResponseBytes),
        );
        value = parseJSON(text);
        wait?.throwIfAborted();
      } catch (cause) {
        throw new FrameError(
          failureCode,
          `application response was not observed: ${operation}`,
          { cause },
        );
      }
      if (!response.ok) {
        let failure;
        try {
          failure = decodeWireValue("APIFailure", value);
        } catch (cause) {
          throw new FrameError(
            failureCode,
            "application error response is invalid",
            { cause },
          );
        }
        throw new ApplicationFailure(failure);
      }
      try {
        if (response.status !== contract.status)
          throw new TypeError("application response status is invalid");
        return decodeHTTPOutput(operation, value);
      } catch (cause) {
        throw new FrameError(failureCode, "application response is invalid", {
          cause,
        });
      }
    });
  }

  async readPublication(publication: PublicationView): Promise<Blob> {
    const expectedBytes = projectNumber(publication.bytes);
    return this.#transport.run(async (signal) => {
      const response = await this.#fetch(publication.path, { signal });
      if (response.status !== 200) {
        await response.body?.cancel();
        throw new Error(
          `Publication download failed (HTTP ${response.status}).`,
        );
      }
      const bytes = await readResponseBytes(response, expectedBytes);
      if (bytes.byteLength !== expectedBytes)
        throw new Error("Publication download ended early.");
      return new Blob([bytes]);
    });
  }

  #fetch(path: string, request: RequestInit): Promise<Response> {
    const url = new URL(path, this.#baseURL);
    if (url.origin !== this.#baseURL.origin)
      throw new TypeError(
        "Application requests must use the workbench origin.",
      );
    const headers = new Headers(request.headers);
    headers.set("Authorization", `Bearer ${this.#credential()}`);
    return fetch(url, {
      ...request,
      headers,
      redirect: "error",
      credentials: "omit",
    });
  }

  control(session: Credentials): HTTPControl {
    return new HTTPControl({
      endpoint: new URL("/frame/control", this.#baseURL).href,
      credential: session.token,
      maximumMessageBytes: projectNumber(session.maxMessageBytes),
      lifetime: this.#transport,
    });
  }
}
