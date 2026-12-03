import { admitOutputSchema } from "./method.test.fixture.js";
import { describe, expect, it } from "vitest";
import { PORTABLE_LIMITS } from "./limits.js";
import { SchemaMismatch } from "./schema.js";

describe("portable sparse arrays", () => {
  it("charges every encoded null before cloning a sparse descriptor", () => {
    const sparse = Array(PORTABLE_LIMITS.maxDescriptorNodes);
    expect(() =>
      admitOutputSchema({ type: "string", default: sparse }),
    ).toThrow(/profile limit/);
    const validate = admitOutputSchema(true);
    expect(() => validate(Array(PORTABLE_LIMITS.maxValueNodes))).toThrow(
      /profile limit/,
    );
  });

  it("validates holes as their encoded null values", () => {
    const onlyStrings = admitOutputSchema({
      type: "array",
      items: { type: "string" },
    });
    const onlyNulls = admitOutputSchema({
      type: "array",
      items: { type: "null" },
    });
    const unique = admitOutputSchema({ type: "array", uniqueItems: true });
    expect(() => onlyStrings(Array(1))).toThrow(SchemaMismatch);
    expect(onlyNulls(Array(1))).toEqual([null]);
    expect(() => unique(Array(2))).toThrow(SchemaMismatch);
  });
});
