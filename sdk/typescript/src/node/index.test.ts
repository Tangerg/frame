import { once } from "node:events";
import { PassThrough, Writable } from "node:stream";
import { createInterface } from "node:readline";
import { describe, it, expect } from "vitest";
import { ExactNumber, stringifyJSON } from "../json.js";
import { Refusal } from "../errors.js";
import {
  Capability,
  collection,
  type ExportRef,
  serve,
  ProcessError,
  validCommandID,
  type Client,
  type RequestOptions,
  type ProcessUnit,
} from "./index.js";
import { PROTOCOL, exactFields } from "./contract.js";
import { Peer } from "./peer.js";
import { PORTABLE_LIMITS } from "./limits.js";
import { decodeMessage, PROCESS_PROTOCOL, WIRE } from "./profile.generated.js";

import { connectUnit, serviceBinding, silent, type HostDispatch } from "./session.test.fixture.js";

const numbers = new Capability({
  protocol: PROTOCOL,
  reference: "math",
  methods: [
    {
      name: "count",
      kind: "query",
      description: "",
      input: { type: "integer" },
      output: { type: "integer" },
      stream: { type: "integer" },
    },
  ],
});

async function connectNumbers(id: string, dispatch: HostDispatch) {
  let client!: Client<typeof numbers>;
  await connectUnit(
    {
      id,
      imports: { numbers },
      exports: {},
      setup({ imports }) {
        client = imports.numbers;
        return {};
      },
    },
    serviceBinding("numbers", numbers),
    dispatch,
  );
  return client;
}

describe("local process author", () => {
  it("refuses malformed grants before setup with definite non-dispatch", async () => {
    let prepared = false;
    await expect(
      connectUnit(
        {
          id: "invalid-grant",
          imports: { numbers },
          exports: {},
          setup() {
            prepared = true;
            return {};
          },
        },
        { numbers: [{ handle: "host-numbers" }] },
      ),
    ).rejects.toMatchObject({ code: WIRE.errors.invalid, outcomeUnknown: false });
    expect(prepared).toBe(false);
  });

  it("keeps the exact service and point export references on collection members", async () => {
    const direct = serviceBinding("numbers", numbers).numbers![0]!;
    const point = {
      handle: "point-member",
      source: {
        ...direct.source,
        export: "contributors",
        contract: { ...direct.source.contract, name: "contributions", digest: "b".repeat(64), kind: "point" },
      },
      valueContract: direct.source.contract,
    };
    let sources: readonly ExportRef[] = [];
    await connectUnit(
      {
        id: "collection-reader",
        imports: { numbers: collection(numbers) },
        exports: {},
        setup({ imports }) {
          sources = imports.numbers.map(({ source }) => source);
          return {};
        },
      },
      { numbers: [direct, point] },
    );
    expect(sources).toEqual([direct.source, point.source]);
    for (const source of sources) {
      expect(Object.isFrozen(source)).toBe(true);
      expect(Object.isFrozen(source.contract)).toBe(true);
    }
  });

  it("rejects a point without its service and a service carrying a second contract before setup", async () => {
    const direct = serviceBinding("numbers", numbers).numbers![0]!;
    const point = { ...direct.source, contract: { ...direct.source.contract, kind: "point" } };
    let prepared = false;
    for (const grant of [
      { ...direct, source: point },
      { ...direct, valueContract: direct.source.contract },
      { ...direct, source: point, valueContract: { ...direct.source.contract, digest: "f".repeat(64) } },
      { ...direct, source: { ...direct.source, release: "" } },
    ]) {
      await expect(
        connectUnit(
          {
            id: "mismatched-grant",
            imports: { numbers: collection(numbers) },
            exports: {},
            setup() {
              prepared = true;
              return {};
            },
          },
          { numbers: [grant] },
        ),
      ).rejects.toMatchObject({ code: WIRE.errors.contract, outcomeUnknown: false });
    }
    expect(prepared).toBe(false);
  });

  it("does not start a unit whose setup returns an undeclared export", async () => {
    const unit = { id: "generous", imports: {}, exports: {}, setup: () => ({ other: {} }) };
    await expect(connectUnit(unit)).rejects.toMatchObject({ code: WIRE.errors.unknown });
  });

  it("keeps a captured setup method on its original class instance", async () => {
    class Unit implements ProcessUnit<{}, {}> {
      id = "class-unit";
      imports = {};
      exports = {};
      #prepared = 0;

      setup() {
        this.#prepared++;
        return {};
      }

      get prepared() {
        return this.#prepared;
      }
    }
    const source = new Unit();
    const serving = connectUnit(source);
    source.setup = () => {
      throw new Error("replacement setup must not run");
    };
    await serving;
    expect(source.prepared).toBe(1);
  });

  it("pins the export contract, streams with acknowledgement and joins shutdown", async () => {
    const input = new PassThrough();
    const output = new PassThrough();
    const responses = createInterface({ input: output })[Symbol.asyncIterator]();
    const run = serve(
      {
        id: "counter",
        imports: {},
        exports: { numbers },
        setup() {
          return {
            numbers: numbers.implement({
              async count(value, ctx) {
                await ctx.emit(value);
                return value;
              },
            }),
          };
        },
      },
      { input, output },
    );
    let id = 0;
    const send = (value: unknown) => input.write(stringifyJSON(value) + "\n");
    const request = (method: string, params: unknown) => send({ id: String(++id), method, params });
    const next = async () => JSON.parse((await responses.next()).value!);
    request("hello", { protocol: PROCESS_PROTOCOL, maxFrameBytes: new ExactNumber("8.192e3") });
    expect(await next()).toMatchObject({
      id: "1",
      result: { exports: { numbers: numbers.identity }, unit: "counter", maxFrameBytes: 8192 },
    });
    request("activate", {});
    expect(await next()).toMatchObject({ error: { code: WIRE.errors.invalid } });
    request("prepare", { imports: {} });
    expect(await next()).toMatchObject({ result: true });
    request("activate", {});
    expect(await next()).toMatchObject({ result: true });
    request("call", { handle: "numbers", member: "count", stream: "s", input: 7 });
    const chunk = await next();
    expect(chunk).toMatchObject({ method: "chunk", params: { stream: "s", value: 7 } });
    send({ id: chunk.id, result: true });
    expect(await next()).toMatchObject({ id: "5", result: 7 });
    request("close", {});
    expect(await next()).toMatchObject({ result: true });
    input.end();
    await run;
  });
  it("refuses an oversized unterminated frame without waiting for EOF", async () => {
    const input = new PassThrough();
    const output = new PassThrough();
    const run = serve({ id: "empty", imports: {}, exports: {}, setup: () => ({}) }, { input, output });
    input.write(Buffer.alloc(WIRE.maxFrameBytes, 32));
    await expect(run).rejects.toThrow(`has more than ${WIRE.maxFrameBytes} bytes`);
  });
});

describe("process outcome evidence", () => {
  it("retires after peer EOF even when a response cannot drain", async () => {
    const { Peer } = await import("./peer.js");
    const input = new PassThrough();
    let writing!: () => void;
    const started = new Promise<void>((resolve) => {
      writing = resolve;
    });
    const output = new Writable({
      write() {
        writing();
      },
    });
    const peer = new Peer(input, output, silent);
    const run = peer.run(async () => true);
    input.write('{"id":"1","method":"test","params":{}}\n');
    await started;
    input.end();
    await run;
    expect(output.destroyed).toBe(true);
  });

  it("distinguishes cancellation before dispatch and an interrupted original call", async () => {
    const { Peer } = await import("./peer.js");
    const input = new PassThrough();
    const output = new PassThrough();
    const peer = new Peer(input, output, silent);
    const reason = new Error("stopped");
    expect(() => peer.request("call", {}, AbortSignal.abort(reason))).toThrow(
      expect.objectContaining({ code: WIRE.errors.cancelled, cause: reason, outcomeUnknown: false }),
    );
    const controller = new AbortController();
    const original = peer.request("call", {}, controller.signal);
    controller.abort(reason);
    await expect(original).rejects.toMatchObject({ code: WIRE.errors.cancelled, cause: reason, outcomeUnknown: true });
    const second = peer.request("call", {}, new AbortController().signal);
    peer.stop(reason);
    await expect(second).rejects.toMatchObject({ code: WIRE.errors.unknown, cause: reason, outcomeUnknown: true });
  });

  it("refuses an excess concurrent request while preserving the live session", async () => {
    const { Peer } = await import("./peer.js");
    const input = new PassThrough();
    const output = new PassThrough();
    const peer = new Peer(input, output, silent);
    const lines = createInterface({ input: output })[Symbol.asyncIterator]();
    let release!: () => void;
    const wait = new Promise<void>((done) => {
      release = done;
    });
    const run = peer.run(async () => {
      await wait;
      return true;
    });
    for (let id = 1; id <= WIRE.maxInFlight + 1; id++) {
      input.write(JSON.stringify({ id: String(id), method: "test", params: {} }) + "\n");
    }
    const refused = JSON.parse((await lines.next()).value!);
    expect(refused).toMatchObject({ id: String(WIRE.maxInFlight + 1), error: { code: WIRE.errors.capacity } });
    release();
    for (let i = 0; i < WIRE.maxInFlight; i++) {
      expect(JSON.parse((await lines.next()).value!).result).toBe(true);
    }
    input.write(JSON.stringify({ id: String(WIRE.maxInFlight + 2), method: "test", params: {} }) + "\n");
    expect(JSON.parse((await lines.next()).value!).result).toBe(true);
    input.end();
    await run;
  });
});

it("dispatches composed methods with their admitted handler table as receiver", async () => {
  const composing = new Capability({
    protocol: PROTOCOL,
    reference: "composing",
    methods: ["part", "whole"].map((name) => ({
      name,
      kind: "query" as const,
      description: "",
      input: { type: "string" as const },
      output: { type: "string" as const },
    })),
  });
  const source = {
    part(value: string) {
      return value + "!";
    },
    whole(value: string) {
      return this.part(value);
    },
  };
  const { host: peer } = await connectUnit({
    id: "composed-handlers",
    imports: {},
    exports: { composing },
    setup: () => ({ composing: source }),
  });
  source.part = () => "replacement must not run";
  expect(
    await peer.request(
      WIRE.methods.call,
      { handle: "composing", member: "whole", input: "kept" },
      new AbortController().signal,
    ),
  ).toBe("kept!");
});

it("joins an imported stream's local consumer before unit cleanup", async () => {
  const started = Promise.withResolvers<void>();
  const finish = Promise.withResolvers<void>();
  let client!: Client<typeof numbers>;
  let cleaned = false;
  const { host: peer } = await connectUnit(
    {
      id: "consumer",
      imports: { numbers },
      exports: {},
      setup({ imports, lifetime }) {
        client = imports.numbers;
        lifetime.cleanup(() => {
          cleaned = true;
        });
        return {};
      },
    },
    serviceBinding("numbers", numbers),
    async (host, method, params, signal) => {
      expect(method).toBe(WIRE.methods.call);
      exactFields(params, ["handle", "member", "input", "stream"]);
      await host.request(WIRE.methods.chunk, { stream: params.stream, value: params.input }, signal);
      return params.input;
    },
  );
  const calling = client.count(1, {
    onChunk: async () => {
      started.resolve();
      await finish.promise;
    },
  });
  const cancelled = expect(calling).rejects.toMatchObject({ outcomeUnknown: true });
  await started.promise;
  let closed = false;
  const closing = peer.request(WIRE.methods.close, {}, new AbortController().signal).then((result) => {
    closed = true;
    return result;
  });
  try {
    await new Promise<void>((resolve) => setImmediate(resolve));
    expect(cleaned).toBe(false);
    expect(closed).toBe(false);
  } finally {
    finish.resolve();
    await cancelled;
    expect(await closing).toBe(true);
  }
  expect(cleaned).toBe(true);
});

describe("query and command invocation identity", () => {
  const operations = new Capability({
    protocol: PROTOCOL,
    reference: "operations",
    methods: [
      { name: "read", kind: "query", description: "", input: { type: "integer" }, output: { type: "integer" } },
      { name: "change", kind: "command", description: "", input: { type: "integer" }, output: { type: "integer" } },
      {
        name: "changeStream",
        kind: "command",
        description: "",
        input: { type: "integer" },
        output: { type: "integer" },
        stream: { type: "integer" },
      },
    ],
  });
  const identities = [" original / operation ", "😀".repeat(PORTABLE_LIMITS.maxCommandIDCharacters)];

  it("forwards caller identities through imported unary and streaming commands", async () => {
    let client!: Client<typeof operations>;
    const requests: Record<string, unknown>[] = [];
    await connectUnit(
      {
        id: "caller",
        imports: { operations },
        exports: {},
        setup({ imports }) {
          client = imports.operations;
          return {};
        },
      },
      serviceBinding("operations", operations),
      async (peer, method, params, signal) => {
        expect(method).toBe(WIRE.methods.call);
        exactFields(params, ["handle", "member", "input"], ["stream", "commandID"]);
        requests.push(params);
        if (params.stream) {
          await peer.request(WIRE.methods.chunk, { stream: params.stream, value: params.input }, signal);
        }
        return params.input;
      },
    );
    const unchecked = client as unknown as Record<
      string,
      (input: unknown, options?: RequestOptions) => Promise<unknown>
    >;
    for (const commandID of [undefined, null, "", "a".repeat(PORTABLE_LIMITS.maxCommandIDCharacters + 1), "\ud800"]) {
      expect(validCommandID(commandID)).toBe(false);
      await expect(unchecked.change!(1, { commandID: commandID as string })).rejects.toThrow("needs a commandID");
    }
    for (const commandID of [null, "", "not-a-query"]) {
      await expect(unchecked.read!(1, { commandID: commandID as string })).rejects.toThrow("cannot have a commandID");
    }
    expect(requests).toEqual([]);
    expect(await client.read(1)).toBe(1);
    expect(Object.hasOwn(requests[0]!, "commandID")).toBe(false);
    const chunks: number[] = [];
    for (const commandID of identities) {
      expect(validCommandID(commandID)).toBe(true);
      expect(await client.change(2, { commandID })).toBe(2);
      expect(
        await client.changeStream(3, {
          commandID,
          onChunk(value) {
            chunks.push(value as number);
          },
        }),
      ).toBe(3);
    }
    expect(requests.slice(1).map((request) => request.commandID)).toEqual(
      identities.flatMap((identity) => [identity, identity]),
    );
    expect(chunks).toEqual([3, 3]);
  });

  it("validates invocation kind before entering handlers and preserves original identity", async () => {
    const received: (string | undefined)[] = [];
    const chunks: unknown[] = [];
    const { host } = await connectUnit(
      {
        id: "receiver",
        imports: {},
        exports: { operations },
        setup: () => ({
          operations: operations.implement({
            read(input, context) {
              received.push(context.commandID);
              return input;
            },
            change(input, context) {
              received.push(context.commandID);
              return input;
            },
            async changeStream(input, context) {
              received.push(context.commandID);
              await context.emit(input);
              return input;
            },
          }),
        }),
      },
      {},
      async (_peer, method, params) => {
        expect(method).toBe(WIRE.methods.chunk);
        exactFields(params, ["stream", "value"]);
        chunks.push(params.value);
        return true;
      },
    );
    const invoke = (member: string, commandID: unknown, stream?: string) =>
      host.request(
        WIRE.methods.call,
        { handle: "operations", member, input: 1, commandID, stream },
        new AbortController().signal,
      );
    for (const commandID of [null, 1]) {
      await expect(invoke("change", commandID)).rejects.toMatchObject({
        code: WIRE.errors.invalid,
        outcomeUnknown: false,
      });
    }
    for (const commandID of [undefined, "", "a".repeat(PORTABLE_LIMITS.maxCommandIDCharacters + 1)]) {
      await expect(invoke("change", commandID)).rejects.toMatchObject({
        code: WIRE.errors.contract,
        outcomeUnknown: false,
      });
    }
    await expect(invoke("read", null)).rejects.toMatchObject({ code: WIRE.errors.invalid, outcomeUnknown: false });
    for (const commandID of ["", "not-a-query"]) {
      await expect(invoke("read", commandID)).rejects.toMatchObject({
        code: WIRE.errors.contract,
        outcomeUnknown: false,
      });
    }
    expect(received).toEqual([]);
    expect(await invoke("read", undefined)).toBe(1);
    for (const commandID of identities) {
      expect(await invoke("change", commandID)).toBe(1);
      expect(await invoke("changeStream", commandID, "original-stream")).toBe(1);
    }
    expect(received).toEqual([undefined, ...identities.flatMap((identity) => [identity, identity])]);
    expect(chunks).toEqual([1, 1]);
  });
});

describe("calling-owner evidence", () => {
  const operations = new Capability({
    protocol: PROTOCOL,
    reference: "operations",
    methods: [
      { name: "read", kind: "query", description: "", input: { type: "integer" }, output: { type: "integer" } },
    ],
  });
  const owner = { id: "operation", origin: "user", parent: "turn", target: { scope: "session", reference: "会话/1" } };

  it("relays the evidence a caller passes", async () => {
    let client!: Client<typeof operations>;
    const relayed: unknown[] = [];
    await connectUnit(
      {
        id: "caller",
        imports: { operations },
        exports: {},
        setup({ imports }) {
          client = imports.operations;
          return {};
        },
      },
      serviceBinding("operations", operations),
      async (_peer, _method, params) => {
        const call = decodeMessage("call", params);
        relayed.push(call.invocation);
        return call.input;
      },
    );
    expect(await client.read(1, { invocation: owner })).toBe(1);
    expect(await client.read(1)).toBe(1);
    await expect(client.read(1, { invocation: { ...owner, parent: owner.id } })).rejects.toThrow(
      "its parent needs a different ID",
    );
    const { id, origin, target } = owner;
    const inherited = { __proto__: { parent: id }, id, origin, target };
    await client.read(1, { invocation: inherited });
    await client.read(1, { invocation: { ...owner, parent: "" } });
    expect(relayed).toStrictEqual([owner, undefined, { id, origin, target }, { id, origin, target }]);
    expect(Object.isFrozen(owner.target)).toBe(false);
  });

  it("hands received evidence to the handler and refuses malformed evidence before it", async () => {
    const received: unknown[] = [];
    const { host } = await connectUnit(
      {
        id: "receiver",
        imports: {},
        exports: { operations },
        setup: () => ({
          operations: operations.implement({
            read(input, context) {
              received.push(context.invocation);
              return input;
            },
          }),
        }),
      },
      {},
      async () => true,
    );
    const invoke = (invocation: unknown) =>
      host.request(
        WIRE.methods.call,
        { handle: "operations", member: "read", input: 1, invocation },
        new AbortController().signal,
      );
    expect(await invoke(owner)).toBe(1);
    expect(await invoke(undefined)).toBe(1);
    for (const forged of [
      { ...owner, parent: owner.id },
      { ...owner, target: { scope: "session", reference: "" } },
      { ...owner, target: { ...owner.target, grant: "extra" } },
      { ...owner, parent: null },
      { ...owner, origin: 7 },
    ]) {
      await expect(invoke(forged)).rejects.toMatchObject({ code: WIRE.errors.invalid, outcomeUnknown: false });
    }
    expect(received).toEqual([owner, undefined]);
  });
});

describe("business refusals", () => {
  const seats = new Capability({
    protocol: PROTOCOL,
    reference: "seats",
    methods: [
      { name: "reserve", kind: "command", description: "", input: { type: "integer" }, output: { type: "integer" } },
    ],
  });

  it("reaches the caller as a definite refusal while other handler failures stay unknown", async () => {
    let failure: unknown;
    const { host } = await connectUnit(
      {
        id: "seats",
        imports: {},
        exports: { seats },
        setup: () => ({
          seats: seats.implement({
            reserve() {
              throw failure;
            },
          }),
        }),
      },
      {},
      async () => true,
    );
    const reserve = () =>
      host.request(
        WIRE.methods.call,
        { handle: "seats", member: "reserve", input: 1, commandID: "reservation" },
        new AbortController().signal,
      );
    failure = new Refusal("quota_exhausted", "no seats remain");
    const refused = reserve();
    await expect(refused).rejects.toBeInstanceOf(Refusal);
    await expect(refused).rejects.toMatchObject({ code: "quota_exhausted", message: "no seats remain" });
    failure = new Error("store unavailable");
    await expect(reserve()).rejects.toMatchObject({ code: WIRE.errors.unknown, outcomeUnknown: true });
  });

  it("is relayed to a caller unchanged", async () => {
    let client!: Client<typeof seats>;
    await connectUnit(
      {
        id: "caller",
        imports: { seats },
        exports: {},
        setup({ imports }) {
          client = imports.seats;
          return {};
        },
      },
      serviceBinding("seats", seats),
      async () => {
        throw new Refusal("quota_exhausted", "no seats remain");
      },
    );
    const refused = client.reserve(1, { commandID: "reservation" });
    await expect(refused).rejects.toBeInstanceOf(Refusal);
    await expect(refused).rejects.toMatchObject({ code: "quota_exhausted", message: "no seats remain" });
  });
});

describe("stream delivery ownership", () => {
  it("delivers chunks to a class consumer with its receiver", async () => {
    class Options implements RequestOptions {
      #chunks: unknown[] = [];

      onChunk(value: unknown) {
        this.#chunks.push(value);
      }

      get chunks() {
        return this.#chunks;
      }
    }
    const client = await connectNumbers("class-consumer", async (peer, _method, params, signal) => {
      exactFields(params, ["handle", "member", "input", "stream"]);
      await peer.request(WIRE.methods.chunk, { stream: params.stream, value: params.input }, signal);
      return params.input;
    });
    const options = new Options();
    await expect(client.count(7, options)).resolves.toBe(7);
    expect(options.chunks).toEqual([7]);
  });

  it("retains consumer rejection when the remote producer ignores the failed acknowledgement", async () => {
    const failure = new Error("original consumer rejected the chunk");
    const client = await connectNumbers("consumer", async (peer, method, params, signal) => {
      expect(method).toBe(WIRE.methods.call);
      exactFields(params, ["handle", "member", "input", "stream"]);
      await peer.request(WIRE.methods.chunk, { stream: params.stream, value: params.input }, signal).catch(() => {});
      return params.input;
    });
    await expect(
      client.count(7, {
        onChunk() {
          throw failure;
        },
      }),
    ).rejects.toMatchObject({ outcomeUnknown: true, cause: failure });
  });

  it("retains the first consumer failure as the cause of an unknown outcome", async () => {
    const failure = new Error("consumer failed");
    const client = await connectNumbers("failed-diagnostic", async (peer, _method, params, signal) => {
      exactFields(params, ["handle", "member", "input", "stream"]);
      await peer.request(WIRE.methods.chunk, { stream: params.stream, value: params.input }, signal).catch(() => {});
      return params.input;
    });
    const result = await client
      .count(7, {
        onChunk() {
          throw failure;
        },
      })
      .catch((error: unknown) => error);
    expect(result).toBeInstanceOf(ProcessError);
    const error = result as ProcessError;
    expect(error.outcomeUnknown).toBe(true);
    expect(error.cause === failure).toBe(true);
    expect(Object.isFrozen(error)).toBe(true);
  });

  it("closes the original streams when a background job throws", async () => {
    const beginFailure = Promise.withResolvers<void>();
    const dispatched = Promise.withResolvers<void>();
    let client!: Client<typeof numbers>;
    const { host, settled, logged } = await connectUnit(
      {
        id: "failed-background-diagnostic",
        imports: { numbers },
        exports: {},
        setup({ imports, onActivate }) {
          client = imports.numbers;
          onActivate((work) => {
            work.start(async () => {
              await beginFailure.promise;
              throw new Error("background job failed");
            });
          });
          return {};
        },
      },
      serviceBinding("numbers", numbers),
      async (_peer, _method, _params, signal) => {
        dispatched.resolve();
        if (!signal.aborted) {
          await new Promise<void>((resolve) => signal.addEventListener("abort", () => resolve(), { once: true }));
        }
        return 7;
      },
    );
    const closed = new Promise<void>((resolve) =>
      host.signal.addEventListener("abort", () => resolve(), { once: true }),
    );
    const pending = client.count(7, { onChunk() {} });
    const rejected = expect(pending).rejects.toMatchObject({ outcomeUnknown: true });
    await dispatched.promise;
    beginFailure.resolve();
    await rejected;
    await closed;
    expect(host.input.destroyed).toBe(true);
    expect(host.output.destroyed).toBe(true);
    const [server] = await settled;
    expect(server).toMatchObject({
      status: "rejected",
      reason: {
        code: "close_failed",
        cause: { status: "released", failures: [expect.objectContaining({ phase: "task" })] },
      },
    });
    expect(logged).toEqual([{ message: "background work failed:", cause: new Error("background job failed") }]);
  });

  it("joins an accepted consumer when a remote final result overtakes its acknowledgement", async () => {
    const entered = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    const final = Promise.withResolvers<void>();

    let consumed = false;
    const client = await connectNumbers("consumer", async (peer, _method, params, signal) => {
      exactFields(params, ["handle", "member", "input", "stream"]);
      void peer.request(WIRE.methods.chunk, { stream: params.stream, value: params.input }, signal).catch(() => {});
      await entered.promise;
      final.resolve();
      return params.input;
    });
    let settled = false;
    const result = client
      .count(7, {
        async onChunk() {
          entered.resolve();
          await release.promise;
          consumed = true;
        },
      })
      .then(
        () => {
          settled = true;
          throw new Error("unacknowledged stream succeeded");
        },
        (error: unknown) => {
          settled = true;
          expect(consumed).toBe(true);
          return error;
        },
      );
    await final.promise;
    await new Promise<void>((resolve) => setImmediate(resolve));
    expect(settled).toBe(false);
    release.resolve();
    expect(await result).toMatchObject({ outcomeUnknown: true });
  });

  it("retains a failed emit when the local producer catches it and returns success", async () => {
    const { host } = await connectUnit(
      {
        id: "producer",
        imports: {},
        exports: { numbers },
        setup() {
          return {
            numbers: numbers.implement({
              async count(value, ctx) {
                await ctx.emit(value).catch(() => {});
                return value;
              },
            }),
          };
        },
      },
      {},
      async () => {
        throw new ProcessError(WIRE.errors.contract, "consumer rejected the chunk");
      },
    );
    await expect(
      host.request(
        WIRE.methods.call,
        { handle: "numbers", member: "count", input: 7, stream: "original-stream" },
        new AbortController().signal,
      ),
    ).rejects.toMatchObject({ code: WIRE.errors.unknown, outcomeUnknown: true });
  });

  it("settles a producer that drops a failed delivery and denies its late emit", async () => {
    let late!: Promise<void>;
    const { host } = await connectUnit(
      {
        id: "producer",
        imports: {},
        exports: { numbers },
        setup() {
          return {
            numbers: numbers.implement({
              async count(value, ctx) {
                if (value === 1) {
                  void ctx.emit(value);
                  await once(ctx.signal, "abort");
                } else {
                  const emitLate = () => {
                    late = ctx.emit(value);
                  };
                  ctx.signal.addEventListener("abort", emitLate, { once: true });
                }
                throw new Error("producer stopped");
              },
            }),
          };
        },
      },
      {},
      async () => {
        throw new ProcessError(WIRE.errors.contract, "consumer rejected the chunk");
      },
    );
    for (const input of [1, 2]) {
      await expect(
        host.request(
          WIRE.methods.call,
          { handle: "numbers", member: "count", input, stream: "original-stream" },
          new AbortController().signal,
        ),
      ).rejects.toMatchObject({ code: WIRE.errors.unknown, outcomeUnknown: true });
    }
    await expect(late).rejects.toMatchObject({ code: WIRE.errors.closed, outcomeUnknown: false });
  });

  it("joins an unawaited producer delivery and denies escaped emitters", async () => {
    const entered = Promise.withResolvers<void>();
    let emitLater!: () => Promise<void>;
    let chunks = 0;
    const { host } = await connectUnit(
      {
        id: "producer",
        imports: {},
        exports: { numbers },
        setup() {
          return {
            numbers: numbers.implement({
              async count(value, ctx) {
                emitLater = () => ctx.emit(value);
                if (value === 1) {
                  void ctx.emit(value);
                  await entered.promise;
                }
                return value;
              },
            }),
          };
        },
      },
      {},
      async (_peer, _method, _params, signal) => {
        chunks++;
        entered.resolve();
        if (!signal.aborted) {
          await new Promise<void>((resolve) => signal.addEventListener("abort", () => resolve(), { once: true }));
        }
        return true;
      },
    );
    const request = (input: number) =>
      host.request(
        WIRE.methods.call,
        { handle: "numbers", member: "count", input, stream: "original-stream" },
        new AbortController().signal,
      );
    await expect(request(1)).rejects.toMatchObject({ outcomeUnknown: true });
    expect(await request(2)).toBe(2);
    await expect(emitLater()).rejects.toMatchObject({ code: WIRE.errors.closed, outcomeUnknown: false });
    expect(chunks).toBe(1);
  });
});

describe("post-dispatch failure evidence", () => {
  it.each([WIRE.methods.prepare, WIRE.methods.activate])(
    "%s cannot turn an author error into a pre-dispatch refusal",
    async (phase) => {
      let entered = 0;
      const fail = () => {
        entered++;
        throw new ProcessError(WIRE.errors.closed, "original callback failed");
      };
      const unit: ProcessUnit<{}, {}> = {
        id: "lifecycle-failure",
        imports: {},
        exports: {},
        setup({ onActivate }) {
          if (phase === WIRE.methods.prepare) fail();
          onActivate(fail);
          return {};
        },
      };
      await expect(connectUnit(unit)).rejects.toMatchObject({ code: WIRE.errors.unknown, outcomeUnknown: true });
      expect(entered).toBe(1);
    },
  );

  const commands = new Capability({
    protocol: PROTOCOL,
    reference: "commands",
    methods: [
      { name: "change", kind: "command", description: "", input: { type: "integer" }, output: { type: "integer" } },
    ],
  });

  it.each([
    { code: WIRE.errors.cancelled, outcome: undefined },
    { code: WIRE.errors.contract, outcome: undefined },
    { code: WIRE.errors.contract, outcome: "unknown" as const },
  ])(
    "does not classify handler error $code with outcome $outcome as non-dispatch after an effect",
    async ({ code, outcome }) => {
      let effects = 0;
      const { host } = await connectUnit({
        id: "mutation",
        imports: {},
        exports: { commands },
        setup() {
          return {
            commands: commands.implement({
              change() {
                effects++;
                throw new ProcessError(code, "handler failed after its effect", { outcome });
              },
            }),
          };
        },
      });
      await expect(
        host.request(
          WIRE.methods.call,
          { handle: "commands", member: "change", commandID: "original-change", input: 1 },
          new AbortController().signal,
        ),
      ).rejects.toMatchObject({
        code: code === WIRE.errors.cancelled ? code : WIRE.errors.unknown,
        outcomeUnknown: true,
      });
      expect(effects).toBe(1);
      await expect(
        host.request(
          WIRE.methods.call,
          { handle: "commands", member: "change", commandID: "original-change", input: "invalid" },
          new AbortController().signal,
        ),
      ).rejects.toMatchObject({
        code: WIRE.errors.contract,
        message: 'input of method change: the value does not satisfy "type": "integer"',
        outcomeUnknown: false,
      });
      expect(effects).toBe(1);
    },
  );

  it("classifies frame rejection before writing as non-dispatch even when cancellation immediately follows", async () => {
    const input = new PassThrough();
    const output = new PassThrough();
    const peer = new Peer(input, output, silent);
    peer.limit(64);
    const controller = new AbortController();
    expect(() => peer.request(WIRE.methods.call, { input: "a".repeat(128) }, controller.signal)).toThrow(
      expect.objectContaining({ code: WIRE.errors.capacity, outcomeUnknown: false }),
    );
    controller.abort(new Error("too late"));
    expect(output.readableLength).toBe(0);
    peer.stop(new Error("finished"));
  });

  it("preserves a confirmed result returned after cancellation instead of replacing it with an unknown reply", async () => {
    const input = new PassThrough();
    const output = new PassThrough();
    const peer = new Peer(input, output, silent);
    const lines = createInterface({ input: output })[Symbol.asyncIterator]();
    const run = peer.run(async (_method, _params, signal) => {
      if (!signal.aborted) {
        await new Promise<void>((resolve) => signal.addEventListener("abort", () => resolve(), { once: true }));
      }
      return "confirmed";
    });
    input.write(JSON.stringify({ id: "1", method: WIRE.methods.call, params: {} }) + "\n");
    input.write(JSON.stringify({ method: WIRE.methods.cancel, params: { id: "1" } }) + "\n");
    expect(JSON.parse((await lines.next()).value!)).toEqual({ id: "1", result: "confirmed" });
    input.end();
    await run;
  });
});
