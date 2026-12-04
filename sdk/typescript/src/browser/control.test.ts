import { expect, it } from "vitest";
import { FrameError } from "../errors.js";
import { isControlRefusal } from "./control.js";

it("treats only admission refusals as proof that a call was refused", () => {
  expect(isControlRefusal(new Error("transport failed"))).toBe(false);
  expect(
    isControlRefusal(new FrameError("outcome_unknown", "acknowledgement lost")),
  ).toBe(false);
  expect(
    isControlRefusal(new FrameError("close_unconfirmed", "exit unknown")),
  ).toBe(false);
  expect(
    isControlRefusal(new FrameError("capacity", "admission refused")),
  ).toBe(true);
});
