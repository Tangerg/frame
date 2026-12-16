import { admittedMethod } from "./method.test.fixture.js";
import { readFileSync } from "node:fs";
import { describe, expect, it, vi } from "vitest";
import { Validator } from "jsonschema";
import { canonicalJSON, freezeJSON, parseJSON, projectNumbers } from "../json.js";
import { digestJSON, type MethodDescriptor } from "./contract.js";
import { compileSchema, identifyJSON, SchemaMismatch } from "./index.js";
import profile from "./profile.generated.json" with { type: "json" };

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
  it("models exactly the method kinds Go publishes", () => {
    const modeled: MethodDescriptor["kind"][] = ["query", "command"];
    expect(profile.descriptors.methodKinds).toEqual(modeled);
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
      for (const value of sample.accepts ?? []) validate(value);
      for (const value of sample.rejects ?? []) expect(() => validate(value)).toThrow(SchemaMismatch);
    });
  }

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
      for (const value of [{}, 1, "ok"]) expect(() => validate(value)).not.toThrow();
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
    ).toThrow("method input must exclude null");
  });

  it("does not treat an engine failure as evidence that input excludes null", () => {
    const failure = new Error("schema engine failed");
    const validate = Validator.prototype.validate;
    const engine = vi.spyOn(Validator.prototype, "validate").mockImplementation(function (
      this: Validator,
      value,
      ...arguments_
    ) {
      if (value === null) throw failure;
      return validate.call(this, value, ...arguments_);
    });
    try {
      expect(() =>
        admittedMethod({
          name: "read",
          kind: "query",
          description: "Read an object.",
          input: { type: "object" },
          output: true,
        }),
      ).toThrow(failure);
    } finally {
      engine.mockRestore();
    }
  });
});
