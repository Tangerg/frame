import type { Readable, Writable } from "node:stream";
import { Refusal } from "../errors.js";
import { isJSONObject, parseJSON, stringifyJSON } from "../json.js";
import { messageOf } from "./contract.js";
import {
  decodeMessage,
  FRAME_DELIMITER,
  MAX_REQUEST_SEQUENCE,
  WRITE_CAPACITY,
  WIRE,
  type Messages,
} from "./profile.generated.js";

const CODES = Object.values(WIRE.errors);
export type ProcessErrorCode = (typeof CODES)[number];
type FailureOptions = ErrorOptions & { outcome?: "unknown" };

export class ProcessError extends Error {
  readonly outcomeUnknown: boolean;

  constructor(
    readonly code: ProcessErrorCode,
    message: string,
    options?: FailureOptions,
  ) {
    super(message, options);
    this.name = "ProcessError";
    this.outcomeUnknown = code === WIRE.errors.unknown || options?.outcome === "unknown";
    Object.freeze(this);
  }

  static afterDispatch(cause: unknown): ProcessError {
    const cancelled =
      cause instanceof ProcessError
        ? cause.code === WIRE.errors.cancelled
        : cause instanceof Error && cause.name === "AbortError";
    if (cancelled) return ProcessError.cancelledAfterDispatch(cause);
    const message = `the request failed and may have taken effect: ${messageOf(cause)}`;
    return new ProcessError(WIRE.errors.unknown, message, { cause });
  }

  static cancelledAfterDispatch(cause: unknown): ProcessError {
    return new ProcessError(WIRE.errors.cancelled, "the request was cancelled and may have taken effect", {
      cause,
      outcome: "unknown",
    });
  }

  static fromReply(received: string, message: string): ProcessError {
    const code = CODES.find((code) => code === received);
    if (!code) throw new TypeError(`the other side answered with the unknown error code ${received}`);
    return new ProcessError(code, message, { outcome: code === WIRE.errors.cancelled ? "unknown" : undefined });
  }
}

type Reply = Messages["result"] | Messages["failure"] | Messages["refused"];
type Dispatch = (method: string, params: unknown, signal: AbortSignal) => Promise<unknown>;
type Pending = { method: string; resolve(value: unknown): void; reject(reason: unknown): void; dispose(): void };
export type FailureLog = (message: string, cause: unknown) => void;

const MAX_REQUEST_SEQUENCE_DIGITS = MAX_REQUEST_SEQUENCE.toString().length;
const FRAME_DELIMITER_BYTES = Buffer.byteLength(FRAME_DELIMITER);
const DISCONNECTED = new ProcessError(WIRE.errors.closed, "the connection is closed");
const UNKNOWN_OUTCOME = "the request failed and may have taken effect; the log of the side that ran it has the reason";

function sequence(id: string): bigint {
  const number = id.length <= MAX_REQUEST_SEQUENCE_DIGITS && /^[1-9][0-9]*$/.test(id) ? BigInt(id) : 0n;
  if (number === 0n || number > MAX_REQUEST_SEQUENCE) {
    throw new TypeError(`the other side sent an invalid request ID, ${JSON.stringify(id)}`);
  }
  return number;
}

export class Peer {
  readonly #pending = new Map<string, Pending>();
  readonly #incoming = new Map<string, AbortController>();
  readonly #active = new Set<Promise<void>>();
  readonly #ended = new AbortController();
  #next = 0n;
  #received = 0n;
  readonly #writing = new Set<(cause: unknown) => void>();
  #limit: number = WIRE.maxFrameBytes;

  /** The log receives why a request failed, because the answer to an unknown outcome does not say it. */
  constructor(
    readonly input: Readable,
    readonly output: Writable,
    readonly log: FailureLog,
  ) {}

  get signal(): AbortSignal {
    return this.#ended.signal;
  }
  limit(bytes: number): void {
    this.#limit = bytes;
  }

  stop(reason: unknown = DISCONNECTED): void {
    if (this.signal.aborted) return;
    const failure = new ProcessError(
      WIRE.errors.unknown,
      "the request may have taken effect; the connection ended before its answer",
      { cause: reason },
    );
    for (const call of this.#pending.values()) {
      call.dispose();
      call.reject(failure);
    }
    this.#pending.clear();
    this.#ended.abort(reason);
    for (const controller of this.#incoming.values()) {
      controller.abort(reason);
    }
    // process.stdout.destroy() does not call back a write that is still blocked.
    for (const reject of this.#writing) {
      reject(reason);
    }
    this.#writing.clear();
    this.input.destroy();
    this.output.destroy();
  }

  #encode(message: Messages["request"] | Messages["cancel"] | Reply): Buffer {
    this.signal.throwIfAborted();
    const data = Buffer.from(stringifyJSON(message) + FRAME_DELIMITER);
    if (data.length > this.#limit) {
      throw new ProcessError(WIRE.errors.capacity, `the message has ${data.length} bytes; the limit is ${this.#limit}`);
    }
    if (this.#writing.size >= WRITE_CAPACITY) {
      throw new ProcessError(WIRE.errors.capacity, "the other side does not read its messages");
    }
    return data;
  }

  async #send(message: Messages["cancel"] | Reply): Promise<void> {
    await this.#write(this.#encode(message));
  }

  async #write(data: Buffer): Promise<void> {
    let failed!: (cause: unknown) => void;
    try {
      await new Promise<void>((resolve, reject) => {
        failed = reject;
        this.#writing.add(failed);
        this.output.write(data, (error) => (error ? reject(error) : resolve()));
      });
    } finally {
      this.#writing.delete(failed);
    }
  }

  request(method: string, params: unknown, signal: AbortSignal): Promise<unknown> {
    if (signal.aborted) {
      throw new ProcessError(WIRE.errors.cancelled, "the request was cancelled before it was sent", {
        cause: signal.reason,
      });
    }
    if (this.signal.aborted) {
      throw new ProcessError(WIRE.errors.closed, DISCONNECTED.message, { cause: this.signal.reason });
    }
    if (this.#pending.size >= WIRE.maxInFlight || this.#next === MAX_REQUEST_SEQUENCE) {
      throw new ProcessError(WIRE.errors.capacity, `${this.#pending.size} requests are still waiting for an answer`);
    }
    const next = this.#next + 1n;
    const id = next.toString();
    const data = this.#encode({ id, method, params });
    this.#next = next;
    return new Promise((resolve, reject) => {
      const abort = () => {
        reject(ProcessError.cancelledAfterDispatch(signal.reason));
        void this.#send({ method: WIRE.methods.cancel, params: { id } }).catch((error) => this.stop(error));
      };
      const dispose = () => signal.removeEventListener("abort", abort);
      this.#pending.set(id, { method, resolve, reject, dispose });
      signal.addEventListener("abort", abort, { once: true });
      void this.#write(data).catch((error) => this.stop(error));
    });
  }

  #receive(data: Buffer, dispatch: Dispatch): void {
    if (data.length + FRAME_DELIMITER_BYTES > this.#limit) throw this.#tooLarge();
    const value = parseJSON(new TextDecoder("utf-8", { fatal: true }).decode(data));
    if (!isJSONObject(value)) throw new TypeError("received something other than a protocol message");
    if (!Object.hasOwn(value, "method")) {
      const kind = Object.hasOwn(value, "error") ? "failure" : Object.hasOwn(value, "refusal") ? "refused" : "result";
      this.#receiveResponse(decodeMessage(kind, value));
    } else if (value.method === WIRE.methods.cancel) {
      const { params } = decodeMessage("cancel", value);
      sequence(params.id);
      this.#incoming.get(params.id)?.abort(new ProcessError(WIRE.errors.cancelled, "the request was cancelled"));
    } else {
      this.#receiveRequest(decodeMessage("request", value), dispatch);
    }
  }

  #tooLarge(): RangeError {
    return new RangeError(`a message from the other side has more than ${this.#limit} bytes`);
  }

  #receiveResponse(reply: Reply): void {
    sequence(reply.id);
    const call = this.#pending.get(reply.id);
    if (!call) throw new TypeError(`the other side answered request ${reply.id}, which waits for no answer`);
    let failure: ProcessError | Refusal | undefined;
    if ("error" in reply) {
      failure = ProcessError.fromReply(reply.error.code, reply.error.message);
    } else if ("refusal" in reply) {
      if (call.method !== WIRE.methods.call) {
        throw new TypeError(`the other side answered ${call.method} with a refusal, which only a call can have`);
      }
      failure = new Refusal(reply.refusal.code, reply.refusal.message);
    }
    this.#pending.delete(reply.id);
    call.dispose();
    if ("result" in reply) {
      call.resolve(reply.result);
    } else {
      call.reject(failure);
    }
  }

  #receiveRequest(value: Messages["request"], dispatch: Dispatch): void {
    const num = sequence(value.id);
    if (num <= this.#received) {
      throw new TypeError(`the other side sent request ${num} after request ${this.#received}`);
    }
    if (!value.method || !isJSONObject(value.params)) {
      throw new TypeError(`request ${num} of the other side has no method or no object with params`);
    }
    this.#received = num;
    if (this.#incoming.size >= WIRE.maxInFlight) {
      const message = `${WIRE.maxInFlight} requests are already running`;
      void this.#send({ id: value.id, error: { code: WIRE.errors.capacity, message } }).catch((error) =>
        this.stop(error),
      );
      return;
    }
    const id = value.id;
    const controller = new AbortController();
    this.#incoming.set(id, controller);
    const task = this.#answer(id, value.method, value.params, controller.signal, dispatch)
      .catch((error) => this.stop(error))
      .finally(() => {
        this.#active.delete(task);
      });
    this.#active.add(task);
  }

  async #answer(
    id: string,
    method: string,
    params: Record<string, unknown>,
    signal: AbortSignal,
    dispatch: Dispatch,
  ): Promise<void> {
    let reply: Reply;
    try {
      const result = await dispatch(method, params, signal);
      reply = { id, result };
    } catch (error) {
      if (error instanceof Refusal && method === WIRE.methods.call) {
        reply = { id, refusal: { code: error.code, message: error.message } };
      } else {
        const reason = error instanceof ProcessError ? error : ProcessError.afterDispatch(error);
        const unknown = reason.code === WIRE.errors.unknown;
        if (unknown) {
          const subject = method === WIRE.methods.call ? `method ${params.member} of ${params.handle}` : method;
          this.log(`${subject} failed:`, reason.cause);
        }
        reply = { id, error: { code: reason.code, message: unknown ? UNKNOWN_OUTCOME : reason.message } };
      }
    } finally {
      this.#incoming.delete(id);
    }
    await this.#send(reply);
  }

  async run(dispatch: Dispatch): Promise<void> {
    const interrupted = (error: Error) => this.stop(error);
    this.output.on("error", interrupted);
    const parts: Buffer[] = [];
    let size = 0;
    try {
      for await (const incoming of this.input) {
        const chunk = Buffer.isBuffer(incoming) ? incoming : Buffer.from(incoming);
        let start = 0;
        while (start < chunk.length && !this.signal.aborted) {
          const end = chunk.indexOf(FRAME_DELIMITER, start);
          const part = chunk.subarray(start, end < 0 ? chunk.length : end);
          size += part.length;
          if (size + FRAME_DELIMITER_BYTES > this.#limit) throw this.#tooLarge();
          parts.push(part);
          if (end < 0) break;
          this.#receive(parts.length === 1 ? part : Buffer.concat(parts, size), dispatch);
          parts.length = 0;
          size = 0;
          start = end + FRAME_DELIMITER_BYTES;
        }
      }
      if (size && !this.signal.aborted) throw new TypeError("the connection ended in the middle of a message");
    } catch (error) {
      this.stop(error);
    } finally {
      this.stop();
      await Promise.allSettled(this.#active);
      this.output.off("error", interrupted);
    }
    if (this.signal.reason !== DISCONNECTED) throw this.signal.reason;
  }
}
