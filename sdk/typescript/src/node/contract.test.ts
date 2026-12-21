import { expect, expectTypeOf, it } from "vitest";
import { ExactNumber } from "../json.js";
import { Capability, PROTOCOL, type Client } from "./contract.js";
import { type Imported, type Provider, collection, optional, isProviderCollection } from "./unit.js";

const shapes = new Capability({
  protocol: PROTOCOL,
  reference: "projection.shapes",
  methods: [
    {
      name: "open",
      kind: "query",
      description: "",
      input: { type: "object", properties: { title: { type: "string" } }, required: ["title"] },
      output: { type: "boolean" },
    },
    {
      name: "closed",
      kind: "query",
      description: "",
      input: { type: "object", additionalProperties: false },
      output: { type: "boolean" },
    },
    {
      name: "typed",
      kind: "query",
      description: "",
      input: {
        type: "object",
        properties: { title: { type: "string" } },
        additionalProperties: { type: "number" },
        required: ["title", "amount"],
      },
      output: { type: "boolean" },
    },
    { name: "constant", kind: "query", description: "", input: { const: 1 }, output: { type: "boolean" } },
    { name: "enumerated", kind: "query", description: "", input: { enum: [1, "empty"] }, output: { type: "boolean" } },
    {
      name: "nested",
      kind: "query",
      description: "",
      input: { const: { items: [1], empty: {} } },
      output: { type: "boolean" },
    },
    {
      name: "stream",
      kind: "query",
      description: "",
      input: { type: "boolean" },
      output: { type: "boolean" },
      stream: { type: "number" },
    },
    { name: "command", kind: "command", description: "", input: { type: "boolean" }, output: { type: "boolean" } },
    {
      name: "streamCommand",
      kind: "command",
      description: "",
      input: { type: "boolean" },
      output: { type: "boolean" },
      stream: { type: "number" },
    },
  ],
});

function checkClientProjection(client: Client<typeof shapes>): void {
  void client.open({ title: "kept", extension: true });
  // @ts-expect-error Required members remain required on an open object.
  void client.open({ extension: true });
  void client.closed({});
  // @ts-expect-error A closed empty object cannot contain another member.
  void client.closed({ extension: true });
  // @ts-expect-error TypeScript's unconstrained empty object type is unsound here.
  void client.closed("not an object");
  void client.typed({ title: "kept", amount: 1n, extra: 2 });
  // @ts-expect-error Required names outside properties use the additional schema.
  void client.typed({ title: "kept" });
  // @ts-expect-error Typed additional members cannot contain booleans.
  void client.typed({ title: "kept", amount: 1, extra: true });
  void client.constant(1n);
  void client.constant(new ExactNumber("1.0"));
  // @ts-expect-error Numeric equality does not admit strings.
  void client.constant("1");
  void client.enumerated(new ExactNumber("1e0"));
  void client.enumerated("empty");
  // @ts-expect-error String enum members retain their literal identity.
  void client.enumerated("other");
  void client.nested({ items: [1n], empty: {} });
  // @ts-expect-error Exact object literals retain their member structure.
  void client.nested({ items: [1], empty: "not an object" });
  void client.stream(true, { onChunk() {} });
  // @ts-expect-error A streaming query requires a consumer before dispatch.
  void client.stream(true);
  // @ts-expect-error Supplying other options does not establish a consumer.
  void client.stream(true, { signal: new AbortController().signal });
  // @ts-expect-error Unary methods cannot accept a stream consumer.
  void client.closed({}, { onChunk() {} });
  // @ts-expect-error Queries do not carry business command identities.
  void client.stream(true, { commandID: "command", onChunk() {} });
  void client.command(true, { commandID: "command" });
  // @ts-expect-error Unary commands retain their required business identity.
  void client.command(true);
  void client.streamCommand(true, { commandID: "command", onChunk() {} });
  // @ts-expect-error A streaming command requires its consumer and identity.
  void client.streamCommand(true, { commandID: "command" });
  // @ts-expect-error A consumer cannot substitute for a command identity.
  void client.streamCommand(true, { onChunk() {} });
}
void checkClientProjection;

function checkDynamicDescriptor(client: Client<Capability>): void {
  void client["loaded"]!(true, {
    commandID: "original-command",
    onChunk: (value: unknown) => {
      void value;
    },
  });
}
void checkDynamicDescriptor;

it("admits the exact values represented by the inferred structural types", () => {
  for (const [name, input] of [
    ["open", { title: "kept", extension: true }],
    ["closed", {}],
    ["typed", { title: "kept", amount: 1n, extra: 2 }],
    ["constant", 1n],
    ["constant", new ExactNumber("1.0")],
    ["enumerated", new ExactNumber("1e0")],
    ["nested", { items: [1n], empty: {} }],
  ] as const)
    expect(() => shapes.method(name).admitInput(input)).not.toThrow();

  for (const [name, input] of [
    ["open", { extension: true }],
    ["closed", { extension: true }],
    ["closed", "not an object"],
    ["typed", { title: "kept" }],
    ["typed", { title: "kept", amount: 1, extra: true }],
    ["constant", "1"],
    ["enumerated", "other"],
    ["nested", { items: [1], empty: "not an object" }],
  ] as const)
    expect(() => shapes.method(name).admitInput(input)).toThrow();
});

it("keeps method and capability identity independent of description prose", () => {
  const descriptor = (description: string, input: unknown) => ({
    protocol: PROTOCOL,
    reference: "projection.prose",
    methods: [{ name: "read", kind: "query" as const, description, input, output: true }],
  });
  const original = new Capability(descriptor("", { type: "string" }));
  const described = new Capability(descriptor("Read.", { type: "string" }));
  const reshaped = new Capability(descriptor("", { type: "number" }));
  expect(described.identity).toBe(original.identity);
  expect(described.method("read").identity).toBe(original.method("read").identity);
  expect(reshaped.identity).not.toBe(original.identity);
  expect(reshaped.method("read").identity).not.toBe(original.method("read").identity);
});

it("uses the Go method identity for an omitted or empty target", () => {
  const read = { name: "read", kind: "query", description: "", input: { type: "integer" }, output: true };
  const descriptor = (target?: string) => ({ protocol: PROTOCOL, reference: "docs", methods: [{ ...read, target }] });
  const implicit = new Capability(descriptor());
  const empty = new Capability(JSON.stringify(descriptor("")));
  expect(empty.descriptor).toEqual(implicit.descriptor);
  expect(empty.method("read").identity).toBe(implicit.method("read").identity);
  expect(empty.identity).toBe(implicit.identity);
  expect(new Capability(descriptor("workspace")).identity).not.toBe(implicit.identity);
  expect(() => new Capability(descriptor(" "))).toThrow();
});

it("checks input nullability even when the same rule was already accepted for output", () => {
  const read = { name: "read", kind: "query", description: "", input: { type: "string" }, output: { type: "null" } };
  const methods = [read, { ...read, name: "next", input: read.output }];
  expect(() => new Capability({ protocol: PROTOCOL, reference: "docs", methods })).toThrow(/exclude null/);
});

it("keeps every possible binding in a dynamic slot", () => {
  const one = optional(shapes);
  const many = collection(shapes);
  type Dynamic = Imported<Record<string, typeof one | typeof many>>;
  expectTypeOf<Dynamic[string]>().toEqualTypeOf<
    Client<typeof shapes> | undefined | readonly Provider<typeof shapes>[]
  >();
  type Mixed = Imported<Record<string, typeof shapes | typeof many>>;
  expectTypeOf<Mixed[string]>().toEqualTypeOf<Client<typeof shapes> | readonly Provider<typeof shapes>[]>();
});

it("admits already decoded external descriptors under the dynamic contract", () => {
  const value: unknown = shapes.descriptor;
  expect(new Capability(value).identity).toBe(shapes.identity);
  const invalid: unknown = { ...shapes.descriptor, methods: null };
  expect(() => new Capability(invalid)).toThrow();
});

function checkMixedImports(slot: Client<typeof shapes> | readonly Provider<typeof shapes>[] | undefined) {
  if (isProviderCollection(slot)) {
    expectTypeOf(slot).toEqualTypeOf<readonly Provider<typeof shapes>[]>();
  } else {
    expectTypeOf(slot).toEqualTypeOf<Client<typeof shapes> | undefined>();
  }
}
void checkMixedImports;
