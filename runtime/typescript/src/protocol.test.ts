import { describe, expect, expectTypeOf, it } from "vitest";
import { decodeControlOutput, decodeProtocolValue, type AcquiredUse } from "./protocol.generated.js";

const acquired: AcquiredUse = { id: "use", owner: { executionId: "execution" }, objects: ["object"] };

describe("generated protocol admission", () => {
  it("admits exactly the values of the Go-owned wire model", () => {
    const value: unknown = acquired;
    const decoded = decodeProtocolValue("AcquiredUse", value);
    expectTypeOf(decoded).toEqualTypeOf<AcquiredUse>();
    expect(decoded).toBe(value);
    for (const [change, problem] of [
      [{ owner: undefined }, "/owner is missing"],
      [{ owner: null }, "/owner is not an object"],
      [{ owner: {} }, "/owner/executionId is missing"],
      [{ objects: null }, "/objects is not an array"],
      [{ objects: ["object", 1] }, "/objects/1 is not a string"],
      [{ extra: true }, "/extra is not known"],
    ] as const) {
      const changed = { ...acquired, ...change };
      expect(() => decodeProtocolValue("AcquiredUse", changed)).toThrow(new TypeError("AcquiredUse" + problem));
      expect(() => decodeControlOutput("acquire", changed)).toThrow(new TypeError("acquire response" + problem));
    }
  });
});
