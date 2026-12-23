import { expect, it, vi } from "vitest";
import { retryable } from "./retryable.js";

it("joins every call to the attempt in progress, including one that the attempt itself makes", async () => {
  let reentered: Promise<string> | undefined;
  const finish = Promise.withResolvers<string>();
  const work = vi.fn(() => {
    reentered = close();
    return finish.promise;
  });
  const close = retryable(work);
  const attempt = close();
  expect(reentered).toBe(attempt);
  expect(close()).toBe(attempt);
  finish.resolve("closed");
  expect(await attempt).toBe("closed");
  expect(work).toHaveBeenCalledOnce();
});

it("starts again after a failure and never after a success", async () => {
  const failure = new Error("not released");
  const work = vi.fn<() => Promise<string>>(async () => "closed");
  work.mockRejectedValueOnce(failure);
  const close = retryable(work);
  await expect(close()).rejects.toBe(failure);
  expect(await close()).toBe("closed");
  expect(await close()).toBe("closed");
  expect(work).toHaveBeenCalledTimes(2);
});
