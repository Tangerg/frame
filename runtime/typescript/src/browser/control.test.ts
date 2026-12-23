import { FrameError } from "@frame/sdk";
import { expect, it } from "vitest";
import { isControlRefusal } from "./control.js";
import { RealmError } from "./error.js";

it("recognizes a refusal only in what the Host decided", () => {
  expect(isControlRefusal(new RealmError("capacity", "admission refused"))).toBe(true);
  for (const error of [
    new FrameError("capacity", "local resource limit"),
    new Error("transport failed"),
    new RealmError("unavailable", "host is not reachable"),
    new RealmError("outcome_unknown", "acknowledgement lost"),
    new RealmError("close_unconfirmed", "exit unknown"),
  ])
    expect(isControlRefusal(error)).toBe(false);
});
