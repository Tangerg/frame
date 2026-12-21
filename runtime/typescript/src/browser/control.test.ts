import { RealmError } from "./error.js";
import { FrameError } from "@frame/sdk";
import { expect, it } from "vitest";
import { isControlRefusal } from "./control.js";

it("treats only admission refusals as proof that a call was refused", () => {
  expect(isControlRefusal(new FrameError("capacity", "local resource limit"))).toBe(false);
  expect(isControlRefusal(new Error("transport failed"))).toBe(false);
  expect(isControlRefusal(new RealmError("outcome_unknown", "acknowledgement lost"))).toBe(false);
  expect(isControlRefusal(new RealmError("close_unconfirmed", "exit unknown"))).toBe(false);
  expect(isControlRefusal(new RealmError("capacity", "admission refused"))).toBe(true);
});
