import { expect, it, vi } from "vitest";
import type { CommandID, ExitScope } from "../protocol.generated.js";
import { ControlChannel } from "./control.js";
import { Outbox } from "./outbox.js";
import { fixture, hostControl } from "./runtime.test.fixture.js";

type Acknowledge = (stated: ExitScope | CommandID) => Promise<void>;

const channelTo = (acknowledge: Acknowledge) =>
  new ControlChannel(hostControl({ ...fixture({}).host, prove: acknowledge, withdraw: acknowledge }));

const first = { method: "prove", input: { executionId: "first" } } as const;
const second = { method: "withdraw", input: { slot: 0, turn: 1 } } as const;
const later = { method: "prove", input: { executionId: "later" } } as const;

it("joins one delivery, which states everything in order and also takes what is recorded meanwhile", async () => {
  const outbox = new Outbox();
  const acknowledgement = Promise.withResolvers<void>();
  const acknowledge = vi.fn<Acknowledge>(() => acknowledgement.promise);
  const channel = channelTo(acknowledge);
  for (const statement of [first, second]) {
    outbox.record(statement, () => {});
  }
  const delivery = outbox.flush(() => channel);
  expect(outbox.flush(() => channel)).toBe(delivery);
  expect(acknowledge).toHaveBeenCalledExactlyOnceWith(first.input, expect.any(AbortSignal));
  outbox.record(later, () => {});
  acknowledgement.resolve();
  await delivery;
  expect(acknowledge.mock.calls.map(([stated]) => stated)).toEqual([first.input, second.input, later.input]);
});

it("never joins a delivery that has ended", async () => {
  const outbox = new Outbox();
  const acknowledge = vi.fn<Acknowledge>(async () => {});
  const channel = channelTo(acknowledge);
  void outbox.flush(() => channel);
  outbox.record(first, () => {});
  await outbox.flush(() => channel);
  expect(acknowledge).toHaveBeenCalledOnce();
});

it("keeps what the Host has not acknowledged, and what follows it, for the next delivery", async () => {
  const outbox = new Outbox();
  const failure = new Error("acknowledgement lost");
  const acknowledge = vi.fn<Acknowledge>(async () => {});
  acknowledge.mockRejectedValueOnce(failure);
  const channel = channelTo(acknowledge);
  const settled = vi.fn();
  for (const statement of [first, second]) {
    outbox.record(statement, () => settled(statement));
  }
  await expect(outbox.flush(() => channel)).rejects.toBe(failure);
  expect(settled).not.toHaveBeenCalled();
  await outbox.flush(() => channel);
  expect(acknowledge.mock.calls.map(([stated]) => stated)).toEqual([first.input, first.input, second.input]);
  expect(settled.mock.calls).toEqual([[first], [second]]);
});

it("repeats a statement over the channel that replaced its retired one", async () => {
  const outbox = new Outbox();
  const settled = vi.fn();
  outbox.record(first, settled);
  const late = Promise.withResolvers<void>();
  const retired = channelTo(() => late.promise);
  const acknowledge = vi.fn<Acknowledge>(async () => {});
  let channel = retired;
  const delivery = outbox.flush(() => channel);
  channel = channelTo(acknowledge);
  retired.retire();
  await delivery;
  late.resolve();
  await late.promise;
  expect(acknowledge).toHaveBeenCalledExactlyOnceWith(first.input, expect.any(AbortSignal));
  expect(settled).toHaveBeenCalledOnce();
});
