import { parseJSON } from "@frame/sdk/json";
import { readResponseBytes } from "@frame/sdk/browser";
import { requestFailure } from "../error.js";

export interface ApplicationRequest<T> {
  readonly method: "GET" | "POST";
  readonly path: string;
  readonly status: number;
  readonly body?: string;
  decode(value: unknown): T;
}

interface ApplicationOptions {
  readonly origin: string;
  readonly credential: string;
  readonly maximumMessageBytes: number;
}

/** Sends requests to the application that served the page, and to no other origin. */
export class ApplicationClient {
  readonly #origin: URL;
  readonly #credential: string;
  readonly #maximumMessageBytes: number;

  constructor({ origin, credential, maximumMessageBytes }: ApplicationOptions) {
    this.#origin = new URL(origin);
    this.#credential = credential;
    this.#maximumMessageBytes = maximumMessageBytes;
  }

  url(path: string): URL {
    const url = new URL(path, this.#origin);
    if (url.origin !== this.#origin.origin) {
      throw new TypeError(`the path ${path} leads to another origin than ${this.#origin.origin}`);
    }
    return url;
  }

  async send<T>(request: ApplicationRequest<T>, signal?: AbortSignal): Promise<T> {
    const { method, path, status, body: requestBody, decode } = request;
    const unanswered = (problem: string, cause: unknown) =>
      requestFailure(`${method} ${path}`, method !== "GET", problem, cause);
    const url = this.url(path);
    let response: Response;
    let body: string;
    try {
      response = await fetch(url, {
        method,
        signal,
        redirect: "error",
        credentials: "omit",
        headers: { Authorization: `Bearer ${this.#credential}`, "Content-Type": "application/json" },
        body: requestBody,
      });
      body = await this.#text(response);
    } catch (cause) {
      throw unanswered("the answer did not arrive", cause);
    }
    if (!response.ok) throw new Error(`${method} ${path} failed with status ${response.status}: ${body}`);
    try {
      if (response.status !== status) throw new TypeError(`its status is ${response.status}, not ${status}`);
      return decode(body === "" ? null : parseJSON(body));
    } catch (cause) {
      throw unanswered("the answer is not valid", cause);
    }
  }

  async #text(response: Response): Promise<string> {
    if (response.body === null) return "";
    const bytes = await readResponseBytes(response, this.#maximumMessageBytes);
    return new TextDecoder("utf-8", { fatal: true }).decode(bytes);
  }
}
