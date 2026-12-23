import { RealmError } from "./error.js";
import type { CloseOutcome, Lifetime } from "@frame/sdk";
import { readResponseBytes } from "@frame/sdk/browser";
import { potentiallyTrustworthy } from "./trust.js";
import { parseFrozenJSON, stringifyJSON } from "@frame/sdk/json";
import {
  CONTROL_MUTATIONS,
  decodeControlOutput,
  isControlProblem,
  PROTOCOL,
  type ControlInputs,
  type ControlOutputs,
} from "../protocol.generated.js";
import type { HostControl } from "./control.js";

export interface HTTPControlOptions {
  readonly endpoint: string;
  readonly credential: string;
  readonly maximumMessageBytes: number;
  readonly lifetime: Lifetime;
  readonly fetch?: typeof fetch;
}

const mutations = new Set<string>(CONTROL_MUTATIONS);

export class HTTPControl implements HostControl {
  readonly #endpoint: string;
  #credential: string;
  readonly #maximumMessageBytes: number;
  readonly #lifetime: Lifetime;
  readonly #fetch: typeof fetch;

  constructor(options: HTTPControlOptions) {
    const { endpoint: endpointValue, credential, maximumMessageBytes, lifetime, fetch: fetchRequest } = options;
    const endpoint = new URL(endpointValue);
    if (
      !["https:", "http:"].includes(endpoint.protocol) ||
      !potentiallyTrustworthy(endpoint) ||
      endpoint.username ||
      endpoint.password ||
      endpoint.hash ||
      typeof credential !== "string" ||
      !credential
    )
      throw new TypeError("control endpoint and realm credential are required");
    if (!Number.isSafeInteger(maximumMessageBytes) || maximumMessageBytes < 1)
      throw new TypeError("control message capacity must be a positive safe integer");
    if (fetchRequest !== undefined && typeof fetchRequest !== "function")
      throw new TypeError("control fetch must be a function");
    this.#endpoint = endpoint.href;
    this.#credential = credential;
    this.#maximumMessageBytes = maximumMessageBytes;
    this.#lifetime = lifetime.branch("authenticated control channel");
    const nativeFetch = globalThis.fetch;
    this.#fetch =
      fetchRequest && fetchRequest !== nativeFetch ? fetchRequest.bind(options) : nativeFetch.bind(globalThis);
    this.#lifetime.cleanup(() => {
      this.#credential = "";
    }, "control-credential");
  }

  async request<K extends keyof ControlInputs>(
    method: K,
    input: ControlInputs[K],
    signal?: AbortSignal,
  ): Promise<ControlOutputs[K]> {
    signal?.throwIfAborted();
    const body = stringifyJSON({ protocol: PROTOCOL, method, input });
    if (new TextEncoder().encode(body).byteLength > this.#maximumMessageBytes)
      throw new RealmError("capacity", "control request capacity exceeded before transmission");
    let reply: Promise<ControlOutputs[K]>;
    try {
      reply = this.#lifetime.run((owner) =>
        this.#send(method, body, signal ? AbortSignal.any([owner, signal]) : owner),
      );
    } catch (cause) {
      // Only the Host can refuse a request. This one never left, so it can be asked again.
      throw new RealmError("unavailable", "control transport accepts no request", { cause });
    }
    return reply;
  }

  async #send<K extends keyof ControlInputs>(method: K, body: string, signal: AbortSignal): Promise<ControlOutputs[K]> {
    const unanswered = (message: string, cause?: unknown) =>
      new RealmError(mutations.has(method) ? "outcome_unknown" : "unavailable", message, { cause });
    let response: Response;
    try {
      response = await this.#fetch(this.#endpoint, {
        method: "POST",
        redirect: "error",
        credentials: "omit",
        headers: { "Content-Type": "application/json", Authorization: `Bearer ${this.#credential}` },
        body,
        signal,
      });
    } catch (cause) {
      throw unanswered("control transport did not return a response", cause);
    }
    let value: unknown;
    try {
      value = parseFrozenJSON(
        new TextDecoder("utf-8", { fatal: true }).decode(await readResponseBytes(response, this.#maximumMessageBytes)),
      );
    } catch (cause) {
      throw unanswered("control response is incomplete or malformed", cause);
    }
    if (!response.ok) {
      if (isControlProblem(value)) throw new RealmError(value.code, value.message);
      throw unanswered("control operation was not confirmed");
    }
    try {
      return decodeControlOutput(method, value);
    } catch (cause) {
      throw unanswered("control response does not match its declared message", cause);
    }
  }

  close(): Promise<CloseOutcome> {
    return this.#lifetime.close();
  }
}
