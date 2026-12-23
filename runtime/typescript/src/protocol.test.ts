import { describe, expect, expectTypeOf, it } from "vitest";
import {
  decodeControlOutput,
  decodeProtocolValue,
  type AcquiredUse,
  type ProtocolValues,
} from "./protocol.generated.js";

const acquired: AcquiredUse = { id: "use", owner: { executionId: "execution" }, objects: ["object"] };

describe("generated protocol admission", () => {
  it("admits exactly the values of the Go-owned wire model", () => {
    const value: unknown = acquired;
    const decoded = decodeProtocolValue("AcquiredUse", value);
    expectTypeOf(decoded).toEqualTypeOf<AcquiredUse>();
    expect(decoded).toBe(value);
    for (const change of [{ owner: undefined }, { owner: "execution" }, { objects: null }, { extra: true }])
      expect(() => decodeProtocolValue("AcquiredUse", { ...acquired, ...change })).toThrow(TypeError);
  });

  it("does not take an omitted or inherited array element for wire data", () => {
    const inherited = Object.setPrototypeOf(Array(1), { 0: "object" });
    for (const objects of [Array(1), inherited])
      expect(() => decodeControlOutput("acquire", { ...acquired, objects })).toThrow(TypeError);
  });

  it("does not take a property of the prototype for a model or a method", () => {
    expect(() => decodeProtocolValue("toString" as keyof ProtocolValues, {})).toThrow(TypeError);
    expect(() => decodeControlOutput("toString" as "poll", {})).toThrow(TypeError);
  });
});
