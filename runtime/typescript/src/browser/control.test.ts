import { FrameError, Lifetime } from "@frame/sdk";
import { expect, it } from "vitest";
import { askHost, ControlChannel } from "./control.js";
import { RealmError } from "./error.js";
import { fixture, hostControl } from "./runtime.test.fixture.js";

it.each([
  { failure: new RealmError("capacity", "admission refused"), refused: true },
  { failure: new FrameError("capacity", "local resource limit"), refused: false },
  { failure: new Error("transport failed"), refused: false },
  { failure: new RealmError("unavailable", "host is not reachable"), refused: false },
  { failure: new RealmError("outcome_unknown", "acknowledgement lost"), refused: false },
  { failure: new RealmError("close_unconfirmed", "exit unknown"), refused: false },
])("ends what it asks for only if the Host decided against it: $failure", async ({ failure, refused }) => {
  const owner = new Lifetime("asked for");
  const channel = new ControlChannel(hostControl({ ...fixture({}).host, admit: () => Promise.reject(failure) }));
  await expect(askHost(owner, channel, "admit", { executionId: "execution" })).rejects.toBe(failure);
  expect(owner.closing).toBe(refused);
  await owner.close();
});
