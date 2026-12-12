import type { PassThrough } from "node:stream";
import { expect, it } from "vitest";
import { Refusal } from "../errors.js";
import { Capability, type Client } from "./index.js";
import { connectUnit, serviceBinding } from "./session.test.fixture.js";
import { PROTOCOL } from "./contract.js";
import profile from "./wire-profile.generated.json" with { type: "json" };

const { wire } = profile;

const bounded = {
  type: "object",
  properties: { value: { type: "integer", maximum: 1 } },
  required: ["value"],
  additionalProperties: false,
} as const;
const contract = new Capability({
  protocol: PROTOCOL,
  reference: "capture.capture",
  methods: [{ name: "read", kind: "query", description: "", input: bounded, output: bounded }],
});

function changingValue() {
  let reads = 0;
  return {
    value: {
      get value() {
        Object.defineProperty(this, "privateValue", { enumerable: false });
        return ++reads;
      },
      privateValue: "hidden before capture",
    },
    reads: () => reads,
  };
}

function recordFrames(output: PassThrough) {
  const frames: string[] = [];
  output.on("data", (frame: Buffer) => frames.push(frame.toString()));
  return frames;
}

it("returns the output value admitted by the method boundary", async () => {
  const result = changingValue();
  const { host, signal, output } = await connectUnit({
    id: "capture-provider",
    imports: {},
    exports: { value: contract },
    setup: () => ({ value: { read: () => result.value } }),
  });
  const frames = recordFrames(output);
  const actual = await host.request(
    wire.methods.call,
    { handle: "value", member: "read", input: { value: 1 } },
    signal,
  );
  expect({ actual, reads: result.reads(), frame: frames.at(-1) }).toEqual({
    actual: { value: 1 },
    reads: 1,
    frame: '{"id":"4","result":{"value":1}}\n',
  });
});

it("cannot turn an output failure into a business refusal after the handler returned", async () => {
  const { host, signal } = await connectUnit({
    id: "capture-provider",
    imports: {},
    exports: { value: contract },
    setup: () => ({
      value: {
        read: () => ({
          get value(): number {
            throw new Refusal("quota", "output unavailable");
          },
        }),
      },
    }),
  });
  await expect(
    host.request(wire.methods.call, { handle: "value", member: "read", input: { value: 1 } }, signal),
  ).rejects.toMatchObject({ code: wire.errors.unknown, outcomeUnknown: true });
});

it("sends the input value admitted by the method boundary", async () => {
  let client!: Client<typeof contract>;
  let actual: unknown;
  const { output } = await connectUnit(
    {
      id: "capture-consumer",
      imports: { value: contract },
      exports: {},
      setup({ imports }) {
        client = imports.value;
        return {};
      },
    },
    serviceBinding("value", contract),
    async (_peer, _method, params) => {
      actual = (params as { input: unknown }).input;
      return { value: 1 };
    },
  );
  const frames = recordFrames(output);
  const argument = changingValue();
  await client.read(argument.value);
  expect({ actual, reads: argument.reads(), frame: frames.at(-1) }).toEqual({
    actual: { value: 1 },
    reads: 1,
    frame: '{"id":"1","method":"call","params":{"handle":"host-value","member":"read","input":{"value":1}}}\n',
  });
});

it("emits the chunk value admitted by the method boundary", async () => {
  const stream = new Capability({
    protocol: PROTOCOL,
    reference: "capture.stream",
    methods: [
      {
        name: "read",
        kind: "query",
        description: "",
        input: { type: "integer" },
        output: { type: "integer" },
        stream: bounded,
      },
    ],
  });
  const chunk = changingValue();
  let actual: unknown;
  const { host, signal, output } = await connectUnit(
    {
      id: "capture-stream",
      imports: {},
      exports: { value: stream },
      setup: () => ({
        value: stream.implement({
          async read(value, context) {
            await context.emit(chunk.value);
            return value;
          },
        }),
      }),
    },
    {},
    async (_peer, _method, params) => {
      actual = (params as { value: unknown }).value;
      return true;
    },
  );
  const frames = recordFrames(output);
  await host.request(
    wire.methods.call,
    { handle: "value", member: "read", input: 1, stream: "capture-stream-handle" },
    signal,
  );
  expect({ actual, reads: chunk.reads(), frame: frames.find((frame) => frame.includes('"method":"chunk"')) }).toEqual({
    actual: { value: 1 },
    reads: 1,
    frame: '{"id":"1","method":"chunk","params":{"stream":"capture-stream-handle","value":{"value":1}}}\n',
  });
});
