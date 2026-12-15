import { admittedMethod } from "./method.test.fixture.js";
import { describe, expect, it } from "vitest";
import { captureJSONInput, ExactNumber, parseJSON, stringifyJSON } from "../json.js";
import { Capability, digestJSON, PROTOCOL } from "./contract.js";
import { compileSchema, CONFLICT_CODE, SchemaMismatch } from "./index.js";

describe("portable JSON admission capture", () => {
  it("captures a record's own enumerable fields before descending into its children", () => {
    function source() {
      const record = {
        child: {
          get value() {
            record.revision = 2;
            return "original";
          },
        },
        revision: 1,
      };
      return record;
    }
    const expected = '{"child":{"value":"original"},"revision":1}';
    expect(stringifyJSON(source())).toBe(expected);
    expect(stringifyJSON(captureJSONInput(source()))).toBe(expected);
    const admit = compileSchema({ const: source() });
    expect(stringifyJSON(admit(source()))).toBe(expected);
    expect(admit(parseJSON(expected))).toEqual(parseJSON(expected));
  });

  it("meters and validates the original date without invoking custom serialization", () => {
    const date = new Date(0);
    const instant = date.toISOString();
    date.toJSON = () => "changed";
    const admit = compileSchema({ const: date });
    expect(admit(date)).toBe(instant);
    expect(admit(instant)).toBe(instant);
    expect(() => admit("changed")).toThrow(SchemaMismatch);
  });

  it("retains repeated enum members and their lexemes through capability admission", () => {
    const schema = parseJSON('{"enum":[1,1.0,1e0]}');
    const descriptor = {
      protocol: PROTOCOL,
      reference: "numbers.repeated-enum",
      methods: [
        {
          name: "read",
          kind: "query",
          description: "Read an original numeric enum member.",
          input: schema,
          output: schema,
          stream: schema,
        },
      ],
    } as const;
    const original = stringifyJSON(descriptor);
    const capability = new Capability(descriptor);
    const method = capability.method("read");

    expect(stringifyJSON(capability.descriptor)).toBe(original);
    expect(stringifyJSON(descriptor)).toBe(original);
    expect(method.identity).toBe(digestJSON({ ...descriptor.methods[0], description: "" }));
    for (const admit of [method.admitInput, method.admitOutput, method.admitChunk!]) {
      expect(stringifyJSON(admit(new ExactNumber("1.00")))).toBe("1.00");
      expect(() => admit(2)).toThrow(SchemaMismatch);
      expect(() => admit("1")).toThrow(SchemaMismatch);
    }
  });

  it("publishes the immutable digest input in callable order", () => {
    const read = {
      name: "read",
      kind: "query",
      description: "Read.",
      input: { type: "string" },
      output: true,
    } as const;
    const write = { ...read, name: "write", kind: "command" } as const;
    const descriptor = { protocol: PROTOCOL, reference: "store", methods: [write, read] };
    const capability = new Capability(descriptor);
    const model = capability.identityModel;
    expect(model.methods.map(({ name, description }) => [name, description])).toEqual([
      ["read", ""],
      ["write", ""],
    ]);
    expect(model.methods[0]).toBe(capability.method("read").identityModel);
    for (const value of [model, model.methods, model.methods[0], model.methods[0]!.input]) {
      expect(Object.isFrozen(value)).toBe(true);
    }
    expect(digestJSON(model)).toBe(capability.identity);
    expect(new Capability({ ...descriptor, methods: [{ ...read, description: "Changed" }, write] }).identity).toBe(
      capability.identity,
    );
    expect(new Capability({ ...descriptor, methods: [read] }).identity).not.toBe(capability.identity);
    expect(CONFLICT_CODE).toBe("command_conflict");
  });

  it("meters and validates the same array element", () => {
    let reads = 0;
    const input = ["initial"];
    Object.defineProperty(input, "0", { enumerable: true, get: () => (++reads === 1 ? "accepted" : "changed") });
    const validate = compileSchema({ type: "array", items: { const: "accepted" } });
    expect(() => validate(input)).not.toThrow();
    expect(reads).toBe(1);
  });

  it("rejects unencodable values at admission and preserves encoded omissions", () => {
    const admit = compileSchema(true);
    expect(() => admit(undefined)).toThrow(TypeError);
    expect(() => admit({ value: Number.MAX_SAFE_INTEGER + 1 })).toThrow(TypeError);
    expect(() => admit(["\ud800"])).toThrow(SyntaxError);
    expect(() => admit({ ["\udfff"]: 1 })).toThrow(SyntaxError);
    expect(stringifyJSON(admit({ ["\udfff"]: undefined, items: [undefined] }))).toBe('{"items":[null]}');
  });

  it("derives a method's descriptor, validator and identity from one capture", () => {
    let reads = 0;
    const stable = {
      name: "inspect",
      kind: "query" as const,
      description: "",
      input: { type: "string" },
      output: { type: "string" },
    };
    const method = admittedMethod({
      ...stable,
      get input() {
        return ++reads < 3 ? { type: "string" } : { type: "number" };
      },
    });
    expect(reads).toBe(1);
    expect(method.descriptor).toEqual(stable);
    expect(method.identity).toBe(admittedMethod(stable).identity);
    expect(() => method.admitInput("accepted")).not.toThrow();
    expect(() => method.admitInput(1)).toThrow(SchemaMismatch);
  });

  it("checks and retains the same capability reference", () => {
    let reads = 0;
    const capability = new Capability({
      protocol: PROTOCOL,
      get reference() {
        return ++reads === 1 ? "accepted" : "changed";
      },
      methods: [
        { name: "inspect", kind: "query", description: "", input: { type: "string" }, output: { type: "string" } },
      ],
    });
    expect(reads).toBe(1);
    expect(capability.descriptor.reference).toBe("accepted");
  });
});
