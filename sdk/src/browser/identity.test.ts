import { expect, it } from "vitest";
import { sameScope } from "./identity.js";

it("identifies a scope by both its id and generation", () => {
  const scope = { scopeId: "document", scopeGeneration: "1" };
  expect(sameScope(scope, { ...scope })).toBe(true);
  expect(sameScope(scope, { ...scope, scopeGeneration: "2" })).toBe(false);
  expect(sameScope(scope, { ...scope, scopeId: "other" })).toBe(false);
});
