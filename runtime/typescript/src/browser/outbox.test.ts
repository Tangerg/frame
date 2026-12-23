import { expect, it, vi } from "vitest";
import type { CloseProof, ProofAcknowledgement } from "../protocol.generated.js";
import { ControlChannel, type HostControl } from "./control.js";
import { ProofOutbox } from "./outbox.js";

const authority = { id: "host", epoch: "original" };

function proof(closeId: string): CloseProof {
  return {
    closeId,
    authority,
    realm: "window",
    execution: { id: "execution", generation: "1" },
    scopeKind: "execution",
  };
}

function acknowledge(value: CloseProof): ProofAcknowledgement {
  return { authority, closeId: value.closeId, recorded: true };
}

function channel(prove: HostControl["prove"] = async (value) => acknowledge(value)): ControlChannel {
  return new ControlChannel(authority, { prove } as HostControl);
}

it("retains capacity for unproven and unacknowledged scopes until each is settled", async () => {
  const outbox = new ProofOutbox(2);
  const settled = { cancelled: vi.fn(), acknowledged: vi.fn() };
  const uncreated = outbox.reserve(settled.cancelled);
  const recorded = outbox.reserve(settled.acknowledged);
  recorded.record(proof("original"));
  expect(() => outbox.reserve()).toThrow(expect.objectContaining({ code: "capacity" }));
  uncreated.cancel();
  expect(settled.cancelled).toHaveBeenCalledOnce();
  const extra = outbox.reserve();
  expect(settled.acknowledged).not.toHaveBeenCalled();
  await outbox.flush(channel());
  expect(settled.acknowledged).toHaveBeenCalledOnce();
  expect(outbox.pending).toEqual([]);
  expect(outbox.empty).toBe(false);
  extra.cancel();
  expect(outbox.empty).toBe(true);
});

it("delivers an earlier reservation that becomes ready while another proof is awaiting acknowledgement", async () => {
  const outbox = new ProofOutbox(2);
  const first = proof("first"),
    earlier = proof("earlier");
  const earlierScope = outbox.reserve();
  outbox.reserve().record(first);
  const acknowledgement = Promise.withResolvers<ProofAcknowledgement>();
  const prove = vi.fn<HostControl["prove"]>(async (value) =>
    value.closeId === first.closeId ? acknowledgement.promise : acknowledge(value),
  );
  const sending = outbox.flush(channel(prove));
  expect(prove).toHaveBeenCalledExactlyOnceWith(first, expect.any(AbortSignal));
  earlierScope.record(earlier);
  acknowledgement.resolve(acknowledge(first));
  await sending;
  expect(prove.mock.calls.map(([value]) => value.closeId)).toEqual([first.closeId, earlier.closeId]);
  expect(outbox.pending).toEqual([]);
  expect(outbox.empty).toBe(true);
});

it("ignores a retired acknowledgement of a proof the current channel already settled", async () => {
  const outbox = new ProofOutbox(1);
  const original = proof("original"),
    next = proof("next-close");
  const settled = vi.fn();
  outbox.reserve(settled).record(original);
  const late = Promise.withResolvers<ProofAcknowledgement>();
  const retired = outbox.flush(channel(() => late.promise));
  const current = channel();
  await outbox.flush(current);
  await retired;
  outbox.reserve(settled).record(next);
  late.resolve(acknowledge(original));
  await late.promise;
  expect(outbox.pending).toEqual([next]);
  expect(settled).toHaveBeenCalledOnce();
  await outbox.flush(current);
  expect(settled).toHaveBeenCalledTimes(2);
  expect(outbox.empty).toBe(true);
});

it("does not join an empty flush after the first proof becomes ready in the same turn", async () => {
  const outbox = new ProofOutbox(1);
  const original = proof("original");
  const scope = outbox.reserve();
  const acknowledgement = Promise.withResolvers<ProofAcknowledgement>();
  const prove = vi.fn<HostControl["prove"]>(() => acknowledgement.promise);
  const current = channel(prove);
  const first = outbox.flush(current);
  scope.record(original);
  let completed = false;
  const second = outbox.flush(current).then(() => {
    completed = true;
  });
  try {
    await first;
    expect(prove).toHaveBeenCalledExactlyOnceWith(original, expect.any(AbortSignal));
    expect(completed).toBe(false);
  } finally {
    acknowledgement.resolve(acknowledge(original));
    await second;
  }
  expect(outbox.empty).toBe(true);
});

it("delivers proofs in recording order even when reservations were made in reverse order", async () => {
  const outbox = new ProofOutbox(2);
  const execution = proof("execution");
  const use: CloseProof = { ...proof("use"), scopeKind: "use", useId: "use" };
  const executionScope = outbox.reserve();
  outbox.reserve().record(use);
  executionScope.record(execution);
  let loseAcknowledgement = true;
  const prove = vi.fn<HostControl["prove"]>(async (value) => {
    if (value.closeId === execution.closeId && loseAcknowledgement) {
      loseAcknowledgement = false;
      throw new Error("execution acknowledgement lost");
    }
    return acknowledge(value);
  });
  const current = channel(prove);
  await expect(outbox.flush(current)).rejects.toThrow("execution acknowledgement lost");
  expect(prove.mock.calls.map(([value]) => value.closeId)).toEqual([use.closeId, execution.closeId]);
  expect(outbox.pending).toEqual([execution]);
  await outbox.flush(current);
  expect(prove.mock.calls.map(([value]) => value.closeId)).toEqual([use.closeId, execution.closeId, execution.closeId]);
  expect(outbox.empty).toBe(true);
});
