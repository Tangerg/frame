import { describe, expect, it } from "vitest";
import { PORTABLE_LIMITS } from "./limits.js";
import { compileSchema, SchemaMismatch } from "./index.js";

describe("portable sparse arrays", () => {
  it("charges every encoded null before cloning a sparse descriptor", () => {
    const sparse = Array(PORTABLE_LIMITS.maxDescriptorNodes);
    expect(() => compileSchema({ type: "string", default: sparse })).toThrow(/number of JSON values/);
    const validate = compileSchema(true);
    expect(() => validate(Array(PORTABLE_LIMITS.maxValueNodes))).toThrow(/number of JSON values/);
  });

  it("validates holes as their encoded null values", () => {
    const onlyStrings = compileSchema({ type: "array", items: { type: "string" } });
    const onlyNulls = compileSchema({ type: "array", items: { type: "null" } });
    const unique = compileSchema({ type: "array", uniqueItems: true });
    expect(() => onlyStrings(Array(1))).toThrow(SchemaMismatch);
    expect(onlyNulls(Array(1))).toEqual([null]);
    const inherited = Array(1);
    Object.setPrototypeOf(inherited, Object.create(Array.prototype, { 0: { value: "inherited" } }));
    expect(onlyNulls(inherited)).toEqual([null]);
    expect(() => unique(Array(2))).toThrow(SchemaMismatch);
  });
});
