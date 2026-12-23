import { expect, it, vi } from "vitest";
import { Lifetime } from "@frame/sdk";
import type { CommandID, ExitScope } from "../protocol.generated.js";
import { ControlChannel } from "./control.js";
import { Outbox } from "./outbox.js";
import { fixture, hostControl, type HostMethods } from "./runtime.test.fixture.js";

type Prove = HostMethods["prove"];

const channelTo = (prove: Prove) => new ControlChannel(hostControl({ ...fixture({}).host, prove }));

function outboxFixture(capacity: number) {
  const outbox = new Outbox(capacity);
  return {
    outbox,
    owe(executionId: string) {
      const scope: ExitScope = { executionId };
      const settled = vi.fn();
      return { scope, settled, lifetime: outbox.owe(scope, () => new Lifetime(executionId), settled) };
    },
  };
}

it("holds the place of a scope until its exit is acknowledged", async () => {
  const { outbox, owe } = outboxFixture(1);
  const { scope, settled, lifetime } = owe("original");
  const open = vi.fn(() => new Lifetime("excess"));
  const refused = () => outbox.owe({ executionId: "excess" }, open, () => {});
  expect(refused).toThrow(expect.objectContaining({ code: "capacity" }));
  await lifetime.close();
  expect(outbox.proofs).toEqual([scope]);
  expect(refused).toThrow(expect.objectContaining({ code: "capacity" }));
  expect(open).not.toHaveBeenCalled();
  expect(settled).not.toHaveBeenCalled();
  await outbox.flush(() => channelTo(async () => {}));
  expect(settled).toHaveBeenCalledOnce();
  expect(outbox.proofs).toEqual([]);
  expect(outbox.empty).toBe(true);
  owe("next");
  expect(outbox.empty).toBe(false);
});

it("joins one delivery, which states every exit in order and also takes those recorded meanwhile", async () => {
  const { outbox, owe } = outboxFixture(3);
  const [later, first, second] = [owe("later"), owe("first"), owe("second")];
  await first.lifetime.close();
  await second.lifetime.close();
  const acknowledgement = Promise.withResolvers<void>();
  const prove = vi.fn<Prove>(() => acknowledgement.promise);
  const channel = channelTo(prove);
  const delivery = outbox.flush(() => channel);
  expect(outbox.flush(() => channel)).toBe(delivery);
  expect(prove).toHaveBeenCalledExactlyOnceWith(first.scope, expect.any(AbortSignal));
  await later.lifetime.close();
  acknowledgement.resolve();
  await delivery;
  expect(prove.mock.calls.map(([scope]) => scope)).toEqual([first.scope, second.scope, later.scope]);
  expect(outbox.empty).toBe(true);
});

it("states exits and withdrawals in the order in which they became true", async () => {
  const { outbox, owe } = outboxFixture(3);
  const [first, second] = [owe("first"), owe("second")];
  const command: CommandID = { slot: 0, turn: 1 };
  const withdrawn = vi.fn();
  await first.lifetime.close();
  outbox.withdraw(command, withdrawn);
  await second.lifetime.close();
  expect(outbox.proofs).toEqual([first.scope, second.scope]);
  const stated: unknown[] = [];
  const state = async (input: unknown) => void stated.push(input);
  const channel = new ControlChannel(hostControl({ ...fixture({}).host, prove: state, withdraw: state }));
  await outbox.flush(() => channel);
  expect(stated).toEqual([first.scope, command, second.scope]);
  expect(withdrawn).toHaveBeenCalledOnce();
  expect(outbox.empty).toBe(true);
});

it("never joins a delivery that has ended", async () => {
  const outbox = new Outbox(1);
  const prove = vi.fn<Prove>(async () => {});
  const channel = channelTo(prove);
  const flush = () => void outbox.flush(() => channel);
  const lifetime = new Lifetime("original");
  // A delivery with nothing to state ends in the turn in which the exit is recorded.
  lifetime.observeExit(flush);
  outbox.owe(
    { executionId: "original" },
    () => lifetime,
    () => {},
  );
  outbox.recorded.addEventListener("recorded", flush);
  await lifetime.close();
  await vi.waitFor(() => expect(outbox.empty).toBe(true));
  expect(prove).toHaveBeenCalledOnce();
});

it("keeps an unacknowledged exit and what follows it for the next delivery", async () => {
  const { outbox, owe } = outboxFixture(2);
  const [first, second] = [owe("first"), owe("second")];
  await first.lifetime.close();
  await second.lifetime.close();
  const prove = vi.fn<Prove>(async () => {});
  const failure = new Error("acknowledgement lost");
  prove.mockRejectedValueOnce(failure);
  const channel = channelTo(prove);
  await expect(outbox.flush(() => channel)).rejects.toBe(failure);
  expect(outbox.proofs).toEqual([first.scope, second.scope]);
  await outbox.flush(() => channel);
  expect(prove.mock.calls.map(([scope]) => scope)).toEqual([first.scope, first.scope, second.scope]);
  expect(first.settled).toHaveBeenCalledOnce();
});

it("states an exit again over the channel that replaced its retired one", async () => {
  const { outbox, owe } = outboxFixture(1);
  const { scope, settled, lifetime } = owe("original");
  await lifetime.close();
  const late = Promise.withResolvers<void>();
  const retired = channelTo(() => late.promise);
  const prove = vi.fn<Prove>(async () => {});
  let channel = retired;
  const delivery = outbox.flush(() => channel);
  channel = channelTo(prove);
  retired.retire();
  await delivery;
  late.resolve();
  await late.promise;
  expect(prove).toHaveBeenCalledExactlyOnceWith(scope, expect.any(AbortSignal));
  expect(settled).toHaveBeenCalledOnce();
});
