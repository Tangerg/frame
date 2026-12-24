import { expect, it, vi } from "vitest";
import { readResponseBytes } from "./browser.js";

it("bounds streamed bytes across chunks and cancels an oversized body", async () => {
  const body = new ReadableStream<Uint8Array>({
    start(controller) {
      controller.enqueue(Uint8Array.of(1));
      controller.enqueue(new Uint8Array());
      controller.enqueue(Uint8Array.of(2, 3));
      controller.close();
    },
  });
  expect(await readResponseBytes(new Response(body), 3)).toEqual(Uint8Array.of(1, 2, 3));
  const cancel = vi.fn();
  const overflow = new ReadableStream<Uint8Array>({
    start(controller) {
      controller.enqueue(Uint8Array.of(1, 2));
    },
    cancel,
  });
  await expect(readResponseBytes(new Response(overflow), 1)).rejects.toThrow("the response has more than 1 bytes");
  expect(cancel).toHaveBeenCalledOnce();
  expect(overflow.locked).toBe(false);
});

it("preserves response admission failure when cancelling its body also fails", async () => {
  const failure = new Error("original body cancellation failed");
  const body = new ReadableStream<Uint8Array>({
    start(controller) {
      controller.enqueue(Uint8Array.of(1, 2));
    },
    cancel() {
      throw failure;
    },
  });
  const result = await readResponseBytes(new Response(body), 1).catch((error: unknown) => error);
  expect(result).toBeInstanceOf(AggregateError);
  const errors = (result as AggregateError).errors;
  expect(errors[0]).toHaveProperty("message", "the response has more than 1 bytes");
  expect(errors[1]).toBe(failure);
  expect(body.locked).toBe(false);
});
