import { randomUUID } from "node:crypto";
import { Refusal } from "../errors.js";
import { closeFailure, Lifetime, type Awaitable } from "../lifetime.js";
import type { ContractKind, ContractMode } from "../protocol.generated.js";
import { validDigest, validName } from "../identity.js";
import { projectNumber } from "../json.js";
import {
  admitCallerInvocation,
  admitShape,
  exactFields,
  type CallContext,
  type Method,
  type RequestOptions,
  type ServiceContract,
} from "./contract.js";
import { Peer, ProcessError } from "./peer.js";
import { StreamCall } from "./stream.js";
import { type Activation, type Exports, type Imported, type Imports, type CapturedUnit } from "./unit.js";
import profile from "./wire-profile.generated.json" with { type: "json" };

type Phase = "new" | "described" | "preparing" | "prepared" | "activating" | "active";
type Handler = (input: unknown, context: CallContext<unknown>) => Awaitable<unknown>;

const { shapes, wire } = profile;
// A process unit binds only portable services and their Points; these typed
// constants keep the comparisons checked against the generated vocabulary.
const portableMode: ContractMode = "portable";
const serviceKind: ContractKind = "service";
const pointKind: ContractKind = "point";

function mismatchedReceiver(): TypeError {
  return new TypeError("stream receiver differs from the declared method");
}

// Only decoding the peer's payload can establish non-dispatch. Author callbacks
// and their results must stay outside this boundary.
function decodeRequest<T>(read: () => T): T {
  try {
    return read();
  } catch (cause) {
    if (cause instanceof ProcessError) throw cause;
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

function checkPortableRef(value: unknown): asserts value is Record<string, unknown> {
  admitShape(value, shapes.contract);
  if (
    !validName(value.name) ||
    !validName(value.version) ||
    !validDigest(value.digest) ||
    value.mode !== portableMode ||
    (value.kind !== serviceKind && value.kind !== pointKind)
  )
    throw new ProcessError(wire.errors.contract, "invalid portable contract identity");
}

export class Instance<I extends Imports, E extends Exports> {
  readonly lifetime = new Lifetime("process unit");
  readonly #streams = new Map<string, (chunk: unknown, wait: AbortSignal) => Promise<void>>();
  #phase: Phase = "new";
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
    this.#expect("activating", "active");
    const { commandID, signal: wait, onChunk, invocation: evidence } = options;
    const invocation = evidence === undefined ? undefined : admitCallerInvocation(evidence);
    const captured = method.admitInvocation(input, commandID);
    const signal = wait === undefined ? this.lifetime.signal : AbortSignal.any([this.lifetime.signal, wait]);
    const invoke = async (active: AbortSignal, stream?: string) => {
      const result = await this.peer.request(
        wire.methods.call,
        { handle, member: method.descriptor.name, input: captured, stream, commandID, invocation },
        active,
      );
      return admitReply(method, result);
    };
    const admitChunk = method.admitChunk;
    if (!admitChunk) {
      if (onChunk !== undefined) throw mismatchedReceiver();
      return this.lifetime.withWork(() => invoke(signal));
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
      return await this.lifetime.withWork(() => call.run((active) => invoke(active, stream)));
    } finally {
      this.#streams.delete(stream);
    }
  }

  #imports(raw: unknown): Imported<I> {
    exactFields(raw, Object.keys(this.unit.imports));
    const values: Record<string, unknown> = Object.create(null);
    for (const [slot, { contract: service, cardinality: mode }] of Object.entries(this.unit.imports)) {
      const bindings = raw[slot];
      if (!Array.isArray(bindings)) throw new TypeError("expected approved bindings");
      if ((mode === "one" && bindings.length !== 1) || (mode === "optional" && bindings.length > 1))
        throw new ProcessError(wire.errors.contract, "import cardinality mismatch");
      const clients = bindings.map((binding: unknown) => {
        admitShape(binding, shapes.grant);
        admitShape(binding.source, shapes.source);
        if (
          !validName(binding.handle) ||
          !validName(binding.source.installationId) ||
          !validName(binding.source.unitId) ||
          !validName(binding.source.export) ||
          !validDigest(binding.source.release)
        )
          throw new ProcessError(wire.errors.contract, "invalid approved provider identity");
        const ref = binding.source.contract;
        checkPortableRef(ref);
        const point = ref.kind === pointKind;
        if (point !== Object.hasOwn(binding, "valueContract"))
          throw new ProcessError(wire.errors.contract, "invalid provider value contract");
        const value = point ? binding.valueContract : ref;
        checkPortableRef(value);
        if (
          value.kind !== serviceKind ||
          value.digest !== service.identity ||
          value.name !== service.descriptor.reference
        )
          throw new ProcessError(wire.errors.contract, "approved provider differs from required service");
        const client = this.#client(binding.handle, service);
        if (mode !== "many") return client;
        const { installationId, release, unitId, export: name } = binding.source;
        return Object.freeze({ source: Object.freeze({ installationId, release, unitId, export: name }), client });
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

  #hello(params: unknown) {
    this.#expect("new");
    const { protocol, limit } = decodeRequest(() => {
      admitShape(params, shapes.hello);
      return { protocol: params.protocol, limit: projectNumber(params.maxFrameBytes) };
    });
    if (protocol !== profile.protocol || !Number.isSafeInteger(limit) || limit < 1)
      throw new ProcessError(wire.errors.contract, "incompatible process profile");
    const maxFrameBytes = Math.min(wire.maxFrameBytes, limit);
    this.peer.limit(maxFrameBytes);
    this.#phase = "described";
    return {
      protocol: profile.protocol,
      unit: this.unit.id,
      maxFrameBytes,
      imports: Object.fromEntries(Object.entries(this.unit.imports).map(([k, t]) => [k, t.contract.identity])),
      exports: Object.fromEntries(Object.entries(this.unit.exports).map(([k, t]) => [k, t.identity])),
    };
  }

  async #advance(
    before: Phase,
    running: Phase,
    complete: Phase,
    signal: AbortSignal,
    perform: () => Awaitable<void>,
  ): Promise<true> {
    this.#expect(before);
    signal.throwIfAborted();
    const admitted = this.lifetime.withWork(async () => {
      this.#phase = running;
      await perform();
      signal.throwIfAborted();
      this.#expect(running);
      this.#phase = complete;
    });
    try {
      await admitted;
      return true;
    } catch (cause) {
      this.lifetime.beginClose();
      throw ProcessError.afterDispatch(cause);
    }
  }

  #prepare(params: unknown, signal: AbortSignal) {
    const imports = decodeRequest(() => {
      admitShape(params, shapes.preparation);
      return this.#imports(params.imports);
    });
    return this.#advance("described", "preparing", "prepared", signal, async () => {
      const handlers = await this.unit.setup({
        imports,
        lifetime: this.lifetime,
        onActivate: (start) => {
          this.#expect("preparing");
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
    return this.#advance("prepared", "activating", "active", signal, () => {
      const activate = this.#activate;
      this.#activate = undefined;
      return activate?.({
        start: (job) => {
          this.#expect("activating", "active");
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
    return true;
  }

  async #chunk(params: unknown, signal: AbortSignal) {
    this.#expect("activating", "active");
    const { stream, value } = decodeRequest(() => {
      admitShape(params, shapes.chunk);
      if (typeof params.stream !== "string") throw new TypeError("expected a stream token");
      return { stream: params.stream, value: params.value };
    });
    const receive = this.#streams.get(stream);
    if (!receive) throw new ProcessError(wire.errors.contract, "unknown stream handle");
    await receive(value, signal);
    return true;
  }

  #boundCall(raw: unknown) {
    this.#expect("active");
    const params = decodeRequest(() => {
      admitShape(raw, shapes.call);
      const { handle, member, stream, commandID, input, invocation } = raw;
      if (
        typeof handle !== "string" ||
        typeof member !== "string" ||
        (stream !== undefined && typeof stream !== "string") ||
        (commandID !== undefined && typeof commandID !== "string")
      )
        throw new TypeError("expected string call identifiers");
      return {
        handle,
        member,
        stream,
        commandID,
        input,
        invocation: invocation === undefined ? undefined : admitCallerInvocation(invocation),
      };
    });
    try {
      if (!Object.hasOwn(this.#exports, params.handle)) throw new TypeError("unknown bound member");
      const service = this.unit.exports[params.handle]!;
      const operation = service.method(params.member);
      const receiver = this.#exports[params.handle]!;
      const handler = receiver[params.member]!;
      const input = operation.admitInvocation(params.input, params.commandID);
      if (operation.admitChunk ? !validName(params.stream) : params.stream !== undefined)
        throw new TypeError("stream mode mismatch");
      return {
        operation,
        handler,
        receiver,
        input,
        stream: params.stream,
        commandID: params.commandID,
        invocation: params.invocation,
      };
    } catch (cause) {
      throw new ProcessError(wire.errors.contract, "service contract mismatch", { cause });
    }
  }

  async #call(params: unknown, signal: AbortSignal): Promise<unknown> {
    const { operation, handler, receiver, input, stream, commandID, invocation } = this.#boundCall(params);
    return this.lifetime.withWork(async (lifetimeSignal) => {
      const active = AbortSignal.any([lifetimeSignal, signal]);
      const call = operation.admitChunk ? new StreamCall(active) : undefined;
      const invoke = async (running: AbortSignal) => {
        running.throwIfAborted();
        const context: CallContext<unknown> = {
          signal: running,
          commandID,
          invocation,
          emit: (chunk) => {
            if (!call || !operation.admitChunk)
              return Promise.reject(new TypeError("method does not support chunk delivery"));
            return call.deliver(running, async (delivery) => {
              const captured = operation.admitChunk!(chunk);
              if ((await this.peer.request(wire.methods.chunk, { stream, value: captured }, delivery)) !== true)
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
