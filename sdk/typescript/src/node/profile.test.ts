import { admittedMethod } from "./method.test.fixture.js";
import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { canonicalJSON, freezeJSON, parseJSON, projectNumbers } from "../json.js";
import { digestJSON, PROTOCOL } from "./contract.js";
import { Capability, compileSchema, identifyJSON, SchemaMismatch } from "./index.js";
import { MethodKindValues } from "./profile.generated.js";

interface ProfileCase {
  name: string;
  schema: unknown;
  admitted: boolean;
  digest: string;
  accepts?: unknown[];
  rejects?: unknown[];
}

const cases = parseJSON(
  readFileSync(new URL("../../../../sdk/go/value/testdata/schema-profile.json", import.meta.url), "utf8"),
) as unknown as ProfileCase[];

describe("shared Go and Node schema profile", () => {
  it("admits the generated method vocabulary and checks nested members before compiling schemas", () => {
    const method = { name: "read", description: "", input: { type: "integer" }, output: true };
    const publish = (member: unknown) =>
      new Capability({ protocol: PROTOCOL, reference: "projection", methods: [member] });
    for (const kind of MethodKindValues) {
      expect(publish({ ...method, kind }).method("read").descriptor.kind).toBe(kind);
    }
    expect(Object.isFrozen(MethodKindValues)).toBe(true);
    for (const member of [
      { ...method, kind: "other" },
      { ...method, kind: MethodKindValues[0], target: 1 },
      { ...method, kind: MethodKindValues[0], extra: true },
      { ...method, kind: MethodKindValues[0], output: undefined },
    ]) {
      expect(() => publish(member)).toThrow();
    }
  });

  it("projects captured values only when all numbers can be represented", () => {
    const admit = compileSchema({ type: "object" });
    const precise = admit(parseJSON('{"count":9007199254740993}'));
    expect(() => projectNumbers(precise)).toThrow(RangeError);
    expect(canonicalJSON(precise)).toBe('{"count":9007199254740993}');
    expect(projectNumbers(admit({ count: 3n }))).toEqual({ count: 3 });
  });

  for (const sample of cases) {
    it(sample.name, () => {
      const identity = identifyJSON(sample.schema);
      expect(identity.canonical).toBe(canonicalJSON(sample.schema));
      expect(identity.digest).toBe(sample.digest);
      if (!sample.admitted) {
        expect(() => compileSchema(sample.schema)).toThrow();
        return;
      }
      const validate = compileSchema(sample.schema);
      expect(digestJSON(sample.schema)).toBe(sample.digest);
      for (const value of sample.accepts ?? []) {
        validate(value);
      }
      for (const value of sample.rejects ?? []) {
        expect(() => validate(value)).toThrow(SchemaMismatch);
      }
    });
  }

  it("checks a data URI that would exhaust the stack of one pattern", () => {
    const validate = compileSchema({ type: "string", format: "resource-uri" });
    const uri = "data:,".padEnd(16 << 20, "a");
    validate(uri);
    expect(() => validate(`${uri} `)).toThrow(SchemaMismatch);
  });

  it("keeps the descriptor and caller members immutable during validation", () => {
    const schema = freezeJSON(
      parseJSON(`{
      "type": "object",
      "properties": {"__proto__": {"type": "string"}, "toString": {"type": "string"}},
      "additionalProperties": false
    }`),
    );
    const validate = compileSchema(schema);
    const instance = Object.freeze({});
    expect(() => validate(instance)).not.toThrow();
    expect(Object.keys(instance)).toEqual([]);
    const declared = freezeJSON(parseJSON('{"__proto__":"value","toString":"value"}'));
    expect(() => validate(declared)).not.toThrow();
    expect(Object.getPrototypeOf(declared)).toBe(Object.prototype);
  });

  it("enforces own-member constraints at the method admission boundary", () => {
    const method = admittedMethod({
      name: "read",
      kind: "query",
      description: "Read a bounded object.",
      input: { type: "object", properties: { ok: { type: "string" } }, additionalProperties: false },
      output: true,
    });
    for (const name of ["__proto__", "constructor", "toString", "hasOwnProperty"]) {
      expect(() => method.admitInput(parseJSON(`{"${name}":7}`))).toThrow();
    }
  });

  it("applies not to method inputs, outputs, and streamed values", () => {
    const excludesNull = { not: { type: "null" } };
    const method = admittedMethod({
      name: "read",
      kind: "query",
      description: "Read non-null values.",
      input: excludesNull,
      output: excludesNull,
      stream: excludesNull,
    });
    for (const validate of [method.admitInput, method.admitOutput, method.admitChunk!]) {
      for (const value of [{}, 1, "ok"]) {
        expect(() => validate(value)).not.toThrow();
      }
      expect(() => validate(null)).toThrow(SchemaMismatch);
    }
    expect(() =>
      admittedMethod({
        name: "read",
        kind: "query",
        description: "Read nullable values.",
        input: { not: { type: "string" } },
        output: true,
      }),
    ).toThrow("the input schema of method read must not allow null");
  });
});
