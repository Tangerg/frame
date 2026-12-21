import { randomUUID } from "node:crypto";
import { FrameError, Refusal } from "../errors.js";
import { closeFailure, Lifetime, type Awaitable } from "../lifetime.js";
import { validContractRef } from "../contracts.js";
import { validDigest, validName } from "../identity.js";
import { compareJSONNumbers, projectNumber } from "../json.js";
import {
  admitCallerInvocation,
  freezeInvocation,
  exactFields,
  type CallContext,
  type Method,
  type RequestOptions,
  type ServiceContract,
} from "./contract.js";
import { Peer, ProcessError } from "./peer.js";
import { StreamCall } from "./stream.js";
import { type Activation, type Exports, type Imported, type Imports, type CapturedUnit } from "./unit.js";
import { ACKNOWLEDGED, decodeMessage, PROCESS_PROTOCOL, startup, wire, type Messages } from "./profile.generated.js";

type Stage = typeof startup.prepare | typeof startup.activate;
type Phase = typeof startup.initial | Stage[keyof Stage];
type Handler = (input: unknown, context: CallContext<unknown>) => Awaitable<unknown>;

function mismatchedReceiver(): TypeError {
  return new TypeError("stream receiver differs from the declared method");
}

// Only decoding the peer's payload can establish non-dispatch. Author callbacks
// and their results must stay outside this boundary.
function decodeRequest<T>(read: () => T): T {
  try {
    return read();
  } catch (cause) {
    throw new ProcessError(wire.errors.invalid, "invalid payload", { cause });
  }
}

// Only the handler can refuse a call. Reading its result can still fail
// after an effect has taken place.
function admitReply(method: Method, result: unknown): unknown {
  try {
    return method.admitOutput(result);
  } catch (cause) {
    throw ProcessError.afterDispatch(cause);
  }
}

export class Instance<I extends Imports, E extends Exports> {
  readonly lifetime = new Lifetime("process unit");
  readonly #streams = new Map<string, (chunk: unknown, wait: AbortSignal) => Promise<void>>();
  #phase: Phase = startup.initial;
  #activate?: (work: Activation) => Awaitable<void>;
  #exports: Readonly<Record<string, Record<string, Handler>>> = Object.freeze({});
  constructor(
    readonly unit: CapturedUnit<I, E>,
    readonly peer: Peer,
  ) {}

  #expect(...expected: readonly Phase[]): void {
    if (this.lifetime.closing || !expected.includes(this.#phase))
      throw new ProcessError(wire.errors.closed, "operation outside its admitted phase");
  }

  #transition(before: Phase, after: Phase): void {
    if (this.lifetime.closing) throw new ProcessError(wire.errors.closed, "unit is closing");
    if (this.#phase !== before) throw new ProcessError(wire.errors.invalid, "invalid lifecycle transition");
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
    this.#expect(startup.activate.running, startup.activate.complete);
    const { commandID, signal: wait, onChunk, invocation: evidence } = options;
    const invocation = evidence === undefined ? undefined : admitCallerInvocation(evidence);
    const captured = method.admitInvocation(input, commandID);
    const signal = wait === undefined ? this.lifetime.signal : AbortSignal.any([this.lifetime.signal, wait]);
    const invoke = async (active: AbortSignal, stream?: string) => {
      const result = await this.peer.request(
        wire.methods.call,
        {
          handle,
          member: method.descriptor.name,
          input: captured,
          stream,
          commandID,
          invocation,
        } satisfies Messages["call"],
        active,
      );
      return admitReply(method, result);
    };
    const admitChunk = method.admitChunk;
    if (!admitChunk) {
      if (onChunk !== undefined) throw mismatchedReceiver();
      return this.#withWork(() => invoke(signal));
    }
    if (typeof onChunk !== "function") throw mismatchedReceiver();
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
    if (Object.keys(raw).length !== Object.keys(this.unit.imports).length)
      throw new ProcessError(wire.errors.contract, "unexpected import slots");
    const values: Record<string, unknown> = Object.create(null);
    for (const [slot, { contract: service, cardinality: mode }] of Object.entries(this.unit.imports)) {
      const bindings = Object.hasOwn(raw, slot) && raw[slot];
      if (!bindings) throw new ProcessError(wire.errors.contract, "missing import slot");
      if ((mode === "one" && bindings.length !== 1) || (mode === "optional" && bindings.length > 1))
        throw new ProcessError(wire.errors.contract, "import cardinality mismatch");
      const clients = bindings.map(({ handle, source, valueContract }) => {
        const ref = source.contract;
        if (
          !validName(handle) ||
          !validName(source.installationId) ||
          !validDigest(source.release) ||
          !validName(source.unitId) ||
          !validName(source.export) ||
          !validContractRef(ref) ||
          ref.mode !== "portable" ||
          (ref.kind === "point") !== (valueContract !== undefined)
        )
          throw new ProcessError(wire.errors.contract, "invalid approved provider identity");
        const value = valueContract ?? ref;
        if (
          (valueContract && (!validContractRef(valueContract) || valueContract.mode !== "portable")) ||
          value.kind !== "service" ||
          value.digest !== service.identity ||
          value.name !== service.descriptor.reference
        )
          throw new ProcessError(wire.errors.contract, "approved provider differs from required service");
        const client = this.#client(handle, service);
        if (mode !== "many") return client;
        Object.freeze(ref);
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
        throw new ProcessError(wire.errors.invalid, "unknown process method");
    }
  }

  #hello(params: unknown): Messages["description"] {
    const { protocol, maxFrameBytes: offered } = decodeRequest(() => decodeMessage("hello", params));
    if (protocol !== PROCESS_PROTOCOL || compareJSONNumbers(offered, 0) <= 0)
      throw new ProcessError(wire.errors.contract, "incompatible process profile");
    // The Go offer is an int64. Negotiate before projecting into a JavaScript number.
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
    // Lifetime refuses entry synchronously. Callback failures belong to the returned promise.
    try {
      return this.lifetime.withWork(work);
    } catch (cause) {
      if (cause instanceof FrameError && (cause.code === "closed" || cause.code === "capacity"))
        throw new ProcessError(wire.errors[cause.code], "unit cannot admit work", { cause });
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
          this.#expect(startup.prepare.running);
          if (this.#activate) throw new TypeError("activation already registered");
          this.#activate = start;
        },
      });
      if (handlers === null || typeof handlers !== "object" || Array.isArray(handlers))
        throw new TypeError("unit implementation must be an object");
      const captured = { ...handlers };
      exactFields(captured, Object.keys(this.unit.exports));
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
          this.#expect(startup.activate.running, startup.activate.complete);
          void this.lifetime.run(job).catch(() => {
            if (!this.lifetime.signal.aborted) this.peer.stop();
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
    if (!receive) throw new ProcessError(wire.errors.contract, "unknown stream handle");
    await receive(value, signal);
    return ACKNOWLEDGED;
  }

  #boundCall(raw: unknown) {
    this.#expect(startup.activate.complete);
    const params = decodeRequest(() => decodeMessage("call", raw));
    const evidence = params.invocation;
    const invocation = evidence && decodeRequest(() => freezeInvocation(evidence));
    try {
      if (!Object.hasOwn(this.#exports, params.handle)) throw new TypeError("unknown bound member");
      const service = this.unit.exports[params.handle]!;
      const operation = service.method(params.member);
      const receiver = this.#exports[params.handle]!;
      const handler = receiver[params.member]!;
      const input = operation.admitInvocation(params.input, params.commandID);
      if (operation.admitChunk ? !validName(params.stream) : params.stream !== undefined)
        throw new TypeError("stream mode mismatch");
      return { operation, handler, receiver, input, stream: params.stream, commandID: params.commandID, invocation };
    } catch (cause) {
      throw new ProcessError(wire.errors.contract, "service contract mismatch", { cause });
    }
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
            if (!call || !operation.admitChunk || !stream)
              return Promise.reject(new TypeError("method does not support chunk delivery"));
            return call.deliver(running, async (delivery) => {
              const captured = operation.admitChunk!(chunk);
              if (
                (await this.peer.request(
                  wire.methods.chunk,
                  { stream, value: captured } satisfies Messages["chunk"],
                  delivery,
                )) !== ACKNOWLEDGED
              )
                throw new Error("chunk not acknowledged");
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
