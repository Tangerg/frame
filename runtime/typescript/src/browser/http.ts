import { positiveInteger, RealmError, requestFailure } from "./error.js";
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

const MUTATIONS = new Set<string>(CONTROL_MUTATIONS);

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
      endpoint.hash
    ) {
      throw new TypeError(
        "the endpoint needs an HTTPS or loopback address, and cannot have a user name, a password or a fragment",
      );
    }
    if (!credential) throw new TypeError("the credential is empty");
    this.#endpoint = endpoint.href;
    this.#credential = credential;
    this.#maximumMessageBytes = positiveInteger(maximumMessageBytes, "maximumMessageBytes");
    const nativeFetch = globalThis.fetch;
    this.#fetch =
      fetchRequest && fetchRequest !== nativeFetch ? fetchRequest.bind(options) : nativeFetch.bind(globalThis);
    this.#lifetime = lifetime.branch("the connection to the Host");
    this.#lifetime.cleanup(() => {
      this.#credential = "";
    }, "the credential");
  }

  async request<K extends keyof ControlInputs>(
    method: K,
    input: ControlInputs[K],
    signal?: AbortSignal,
  ): Promise<ControlOutputs[K]> {
    signal?.throwIfAborted();
    const body = stringifyJSON({ protocol: PROTOCOL, method, input });
    const bytes = new TextEncoder().encode(body).byteLength;
    if (bytes > this.#maximumMessageBytes) {
      throw new RealmError("capacity", `${method} has ${bytes} bytes; the limit is ${this.#maximumMessageBytes}`);
    }
    let reply: Promise<ControlOutputs[K]>;
    try {
      reply = this.#lifetime.run((owner) =>
        this.#send(method, body, signal ? AbortSignal.any([owner, signal]) : owner),
      );
    } catch (cause) {
      throw requestFailure(method, false, "it was not sent", cause);
    }
    return reply;
  }

  async #send<K extends keyof ControlInputs>(method: K, body: string, signal: AbortSignal): Promise<ControlOutputs[K]> {
    const unanswered = (problem: string, cause?: unknown) =>
      requestFailure(method, MUTATIONS.has(method), problem, cause);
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
      throw unanswered("the Host did not answer", cause);
    }
    let value: unknown;
    try {
      value = parseFrozenJSON(
        new TextDecoder("utf-8", { fatal: true }).decode(await readResponseBytes(response, this.#maximumMessageBytes)),
      );
    } catch (cause) {
      throw unanswered(`the Host answered with status ${response.status}, but not with complete JSON`, cause);
    }
    if (!response.ok) {
      if (isControlProblem(value)) throw new RealmError(value.code, value.message);
      throw unanswered(`the Host answered with status ${response.status}`);
    }
    try {
      return decodeControlOutput(method, value);
    } catch (cause) {
      throw unanswered("the answer of the Host is not valid", cause);
    }
  }

  close(): Promise<CloseOutcome> {
    return this.#lifetime.close();
  }
}
