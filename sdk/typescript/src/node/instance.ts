import { randomUUID } from "node:crypto";
import { FrameError, Refusal } from "../errors.js";
import { closeFailure, Lifetime, type Awaitable } from "../lifetime.js";
import { validContractRef } from "../contracts.js";
import { validDigest, validName } from "../identity.js";
import { compareJSONNumbers, jsonNumberLiteral, projectNumber } from "../json.js";
import {
  admitCallerInvocation,
  describing,
  freezeInvocation,
  exactFields,
  messageOf,
  type CallContext,
  type Method,
  type RequestOptions,
  type ServiceContract,
} from "./contract.js";
import { Peer, ProcessError, type ProcessErrorCode } from "./peer.js";
import { StreamCall } from "./stream.js";
import { type Activation, type Exports, type Imported, type Imports, type CapturedUnit } from "./unit.js";
import { ACKNOWLEDGED, decodeMessage, PROCESS_PROTOCOL, startup, wire, type Messages } from "./profile.generated.js";

type Stage = typeof startup.prepare | typeof startup.activate;
type Phase = typeof startup.initial | Stage[keyof Stage];
type Handler = (input: unknown, context: CallContext<unknown>) => Awaitable<unknown>;

function refusing<T>(code: ProcessErrorCode, read: () => T): T {
  try {
    return read();
  } catch (cause) {
    throw new ProcessError(code, messageOf(cause), { cause });
  }
}

function decodeRequest<T>(read: () => T): T {
  return refusing(wire.errors.invalid, read);
}

function provides(service: ServiceContract, { handle, source, valueContract }: Messages["grant"]): boolean {
  const { contract } = source;
  const value = valueContract ?? contract;
  return (
    validName(handle) &&
    validName(source.installationId) &&
    validDigest(source.release) &&
    validName(source.unitId) &&
    validName(source.export) &&
    validContractRef(contract) &&
    contract.mode === "portable" &&
    (contract.kind === "point") === (valueContract !== undefined) &&
    validContractRef(value) &&
    value.mode === "portable" &&
    value.kind === "service" &&
    value.digest === service.identity &&
    value.name === service.descriptor.reference
  );
}

function admitReply(method: Method, result: unknown): unknown {
  try {
    return method.admitOutput(result);
  } catch (cause) {
    throw ProcessError.afterDispatch(cause);
  }
}

export class Instance<I extends Imports, E extends Exports> {
  readonly lifetime: Lifetime;
  readonly #streams = new Map<string, (chunk: unknown, wait: AbortSignal) => Promise<void>>();
  #phase: Phase = startup.initial;
  #activate?: (work: Activation) => Awaitable<void>;
  #exports: Readonly<Record<string, Record<string, Handler>>> = Object.freeze({});
  constructor(
    readonly unit: CapturedUnit<I, E>,
    readonly peer: Peer,
  ) {
    this.lifetime = new Lifetime(`unit ${unit.id}`);
  }

  #expect(problem: string, ...expected: readonly Phase[]): void {
    if (this.lifetime.closing || !expected.includes(this.#phase)) throw new ProcessError(wire.errors.closed, problem);
  }

  #transition(before: Phase, after: Phase): void {
    if (this.lifetime.closing) throw new ProcessError(wire.errors.closed, "the unit is closing");
    if (this.#phase !== before) {
      throw new ProcessError(wire.errors.invalid, "hello, prepare and activate are accepted once and in this order");
    }
    this.#phase = after;
  }

  #client(handle: string, service: ServiceContract) {
    return Object.freeze(
      Object.fromEntries(
        service.descriptor.methods.map((descriptor) => {
          const method = service.method(descriptor.name);
          return [
            descriptor.name,
            (input: unknown, options: RequestOptions = {}) => this.#request(handle, method, input, options),
          ];
        }),
      ),
    );
  }

  async #request(handle: string, method: Method, input: unknown, options: RequestOptions): Promise<unknown> {
    this.#expect(
      "a unit can call its imports only while it is active",
      startup.activate.running,
      startup.activate.complete,
    );
    const { name } = method.descriptor;
    const { commandID, signal: wait, onChunk, invocation: evidence } = options;
    const invocation = evidence === undefined ? undefined : admitCallerInvocation(evidence);
    const captured = method.admitInvocation(input, commandID);
    const signal = wait === undefined ? this.lifetime.signal : AbortSignal.any([this.lifetime.signal, wait]);
    const invoke = async (active: AbortSignal, stream?: string) => {
      const result = await this.peer.request(
        wire.methods.call,
        { handle, member: name, input: captured, stream, commandID, invocation } satisfies Messages["call"],
        active,
      );
      return admitReply(method, result);
    };
    const admitChunk = method.admitChunk;
    if (!admitChunk) {
      if (onChunk !== undefined) throw new TypeError(`method ${name} sends no chunks and cannot take an onChunk`);
      return this.#withWork(() => invoke(signal));
    }
    if (typeof onChunk !== "function") throw new TypeError(`method ${name} sends chunks and needs an onChunk`);
    return this.#stream(signal, (chunk) => Reflect.apply(onChunk, options, [admitChunk(chunk)]), invoke);
  }

  async #stream<T>(
    signal: AbortSignal,
    consume: (chunk: unknown) => Awaitable<void>,
    invoke: (active: AbortSignal, stream: string) => Promise<T>,
  ): Promise<T> {
    const stream = randomUUID();
    const call = new StreamCall(signal);
    this.#streams.set(stream, (chunk, wait) =>
      call.deliver(wait, async () => {
        await consume(chunk);
      }),
    );
    try {
      return await this.#withWork(() => call.run((active) => invoke(active, stream)));
    } finally {
      this.#streams.delete(stream);
    }
  }

  #imports(raw: Messages["preparation"]["imports"]): Imported<I> {
    const [offered, declared] = [Object.keys(raw).length, Object.keys(this.unit.imports).length];
    if (offered !== declared) {
      throw new ProcessError(
        wire.errors.contract,
        `the Host offers ${offered} imports, but the unit declares ${declared}`,
      );
    }
    const values: Record<string, unknown> = Object.create(null);
    for (const [slot, { contract: service, cardinality: mode }] of Object.entries(this.unit.imports)) {
      const bindings = Object.hasOwn(raw, slot) && raw[slot];
      if (!bindings) throw new ProcessError(wire.errors.contract, `the Host does not offer import ${slot}`);
      if ((mode === "one" && bindings.length !== 1) || (mode === "optional" && bindings.length > 1)) {
        throw new ProcessError(
          wire.errors.contract,
          `the Host offers ${bindings.length} providers for import ${slot}, which takes ${mode === "one" ? "one" : "at most one"}`,
        );
      }
      const clients = bindings.map((grant) => {
        if (!provides(service, grant)) {
          throw new ProcessError(
            wire.errors.contract,
            `the Host offers a provider for import ${slot} that does not have contract ${service.descriptor.reference}`,
          );
        }
        const { handle, source } = grant;
        const client = this.#client(handle, service);
        if (mode !== "many") return client;
        Object.freeze(source.contract);
        return Object.freeze({ source: Object.freeze(source), client });
      });
      values[slot] = mode === "many" ? Object.freeze(clients) : clients[0];
    }
    return Object.freeze(values) as Imported<I>;
  }

  async dispatch(method: string, params: unknown, signal: AbortSignal): Promise<unknown> {
    switch (method) {
      case wire.methods.hello:
        return this.#hello(params);
      case wire.methods.prepare:
        return this.#prepare(params, signal);
      case wire.methods.activate:
        return this.#activateUnit(params, signal);
      case wire.methods.close:
        return this.#close(params, signal);
      case wire.methods.chunk:
        return this.#chunk(params, signal);
      case wire.methods.call:
        return this.#call(params, signal);
      default:
        throw new ProcessError(wire.errors.invalid, `there is no method ${method}`);
    }
  }

  #hello(params: unknown): Messages["description"] {
    const { protocol, maxFrameBytes: offered } = decodeRequest(() => decodeMessage("hello", params));
    if (protocol !== PROCESS_PROTOCOL) {
      throw new ProcessError(
        wire.errors.contract,
        "the Host and the plugin were built with different versions of the process protocol",
      );
    }
    if (compareJSONNumbers(offered, 0) <= 0) {
      throw new ProcessError(
        wire.errors.contract,
        `maxFrameBytes is ${jsonNumberLiteral(offered)}; it must be positive`,
      );
    }
    const maxFrameBytes =
      compareJSONNumbers(offered, wire.maxFrameBytes) > 0 ? wire.maxFrameBytes : projectNumber(offered);
    this.#transition(startup.initial, startup.prepare.before);
    this.peer.limit(maxFrameBytes);
    return {
      protocol: PROCESS_PROTOCOL,
      unit: this.unit.id,
      maxFrameBytes,
      imports: Object.fromEntries(Object.entries(this.unit.imports).map(([k, t]) => [k, t.contract.identity])),
      exports: Object.fromEntries(Object.entries(this.unit.exports).map(([k, t]) => [k, t.identity])),
    };
  }

  #withWork<T>(work: (signal: AbortSignal) => Awaitable<T>): Promise<T> {
    try {
      return this.lifetime.withWork(work);
    } catch (cause) {
      if (cause instanceof FrameError && (cause.code === "closed" || cause.code === "capacity")) {
        throw new ProcessError(wire.errors[cause.code], cause.message, { cause });
      }
      throw cause;
    }
  }

  #advance(stage: Stage, signal: AbortSignal, perform: () => Awaitable<void>) {
    return this.#withWork(async () => {
      signal.throwIfAborted();
      this.#transition(stage.before, stage.running);
      try {
        await perform();
        signal.throwIfAborted();
        this.#transition(stage.running, stage.complete);
        return ACKNOWLEDGED;
      } catch (cause) {
        this.lifetime.beginClose();
        throw ProcessError.afterDispatch(cause);
      }
    });
  }

  #prepare(params: unknown, signal: AbortSignal) {
    const imports = this.#imports(decodeRequest(() => decodeMessage("preparation", params)).imports);
    return this.#advance(startup.prepare, signal, async () => {
      const handlers = await this.unit.setup({
        imports,
        lifetime: this.lifetime,
        onActivate: (start) => {
          this.#expect("onActivate can only be called during setup", startup.prepare.running);
          if (this.#activate) throw new TypeError("onActivate can only be called once");
          this.#activate = start;
        },
      });
      const captured = { ...handlers };
      describing("the result of setup", () => exactFields(captured, Object.keys(this.unit.exports)));
      const table: Record<string, Record<string, Handler>> = Object.create(null);
      for (const [name, contract] of Object.entries(this.unit.exports)) {
        table[name] = contract.implement(captured[name]!) as Record<string, Handler>;
      }
      this.#exports = Object.freeze(table);
    });
  }

  #activateUnit(params: unknown, signal: AbortSignal) {
    decodeRequest(() => exactFields(params, []));
    return this.#advance(startup.activate, signal, () => {
      const activate = this.#activate;
      this.#activate = undefined;
      return activate?.({
        start: (job) => {
          this.#expect(
            "background work can start only while the unit is active",
            startup.activate.running,
            startup.activate.complete,
          );
          void this.lifetime.run(job).catch((cause) => {
            if (this.lifetime.signal.aborted) return;
            this.peer.log("background work failed:", cause);
            this.peer.stop();
          });
        },
      });
    });
  }

  async #close(params: unknown, signal: AbortSignal) {
    decodeRequest(() => exactFields(params, []));
    const failure = closeFailure(await this.lifetime.close(signal));
    if (failure) throw ProcessError.afterDispatch(failure);
    return ACKNOWLEDGED;
  }

  async #chunk(params: unknown, signal: AbortSignal) {
    const { stream, value } = decodeRequest(() => decodeMessage("chunk", params));
    const receive = this.#streams.get(stream);
    if (!receive) {
      throw new ProcessError(wire.errors.contract, "no running call receives chunks under this stream token");
    }
    await receive(value, signal);
    return ACKNOWLEDGED;
  }

  #boundCall(raw: unknown) {
    this.#expect("the unit is not active", startup.activate.complete);
    const params = decodeRequest(() => decodeMessage("call", raw));
    const { handle, member, commandID, stream, invocation: evidence } = params;
    const invocation = evidence && decodeRequest(() => freezeInvocation(evidence));
    return refusing(wire.errors.contract, () => {
      if (!Object.hasOwn(this.#exports, handle)) throw new TypeError("the handle does not belong to a service");
      const operation = this.unit.exports[handle]!.method(member);
      const receiver = this.#exports[handle]!;
      const handler = receiver[member]!;
      const input = operation.admitInvocation(params.input, commandID);
      if (operation.admitChunk && !validName(stream)) {
        throw new TypeError(`method ${member} sends chunks and needs a stream token`);
      }
      if (!operation.admitChunk && stream !== undefined) {
        throw new TypeError(`method ${member} sends no chunks and cannot take a stream token`);
      }
      return { operation, handler, receiver, input, stream, commandID, invocation };
    });
  }

  async #call(params: unknown, signal: AbortSignal): Promise<unknown> {
    const { operation, handler, receiver, input, stream, commandID, invocation } = this.#boundCall(params);
    return this.#withWork(async (lifetimeSignal) => {
      const active = AbortSignal.any([lifetimeSignal, signal]);
      const call = operation.admitChunk ? new StreamCall(active) : undefined;
      const invoke = async (running: AbortSignal) => {
        running.throwIfAborted();
        const context: CallContext<unknown> = {
          signal: running,
          commandID,
          invocation,
          emit: (chunk) => {
            if (!call || !operation.admitChunk || !stream) {
              return Promise.reject(
                new TypeError(`method ${operation.descriptor.name} is not declared to send chunks`),
              );
            }
            return call.deliver(running, async (delivery) => {
              const captured = operation.admitChunk!(chunk);
              if (
                (await this.peer.request(
                  wire.methods.chunk,
                  { stream, value: captured } satisfies Messages["chunk"],
                  delivery,
                )) !== ACKNOWLEDGED
              ) {
                throw new Error("the other side did not answer the chunk with true");
              }
            });
          },
        };
        let result: unknown;
        try {
          result = await Reflect.apply(handler, receiver, [input, context]);
        } catch (cause) {
          if (cause instanceof Refusal) throw cause;
          throw ProcessError.afterDispatch(cause);
        }
        return admitReply(operation, result);
      };
      return call ? call.run(invoke) : invoke(active);
    });
  }
}
