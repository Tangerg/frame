import { describe, expect, it } from "vitest";
import { callbackFailures } from "../../../scripts/testdata/callback-observation.test.fixture.js";
import { FrameError } from "./errors.js";
import { closeFailure, Lifetime, type CloseOutcome } from "./lifetime.js";

const nonErrorFailures = [
  { name: "plain thrown value", thrown: () => ({ reason: "resource failed" }), detail: "a thrown object" },
  { name: "thrown string", thrown: () => "resource failed", detail: "resource failed" },
];

describe.each(nonErrorFailures)("bounded lifetime failures: $name", ({ thrown, detail }) => {
  it("settles failed cleanup and retains the original late-release authority", async () => {
    const owner = new Lifetime("cleanup");
    let attempts = 0;
    const resource = owner.cleanup(() => {
      attempts++;
      throw thrown();
    }, "resource");
    const exit = owner.beginClose();
    expect(await exit.settled()).toMatchObject({
      status: "unconfirmed",
      pending: ["resource"],
      failures: [{ phase: "cleanup", label: "resource", detail }],
    });
    resource.confirmReleased("original resource terminated");
    expect(await exit.wait()).toMatchObject({ status: "released", pending: [] });
    expect(attempts).toBe(1);
  });

  it("joins a rejected task without creating a second rejection", async () => {
    const owner = new Lifetime("task");
    const error = thrown();
    await expect(
      owner.run(() => {
        throw error;
      }),
    ).rejects.toBe(error);
    expect(await owner.close()).toMatchObject({
      status: "released",
      failures: [{ phase: "task", label: "task", detail }],
    });
  });

  it("joins a child after its original resource confirms release", async () => {
    const parent = new Lifetime("parent");
    const child = parent.branch("child");
    const resource = child.cleanup(() => {
      throw thrown();
    }, "resource");
    expect((await parent.close()).status).toBe("unconfirmed");
    resource.confirmReleased("original resource terminated");
    expect(await parent.wait()).toMatchObject({
      status: "released",
      failures: [{ phase: "cleanup", label: "resource", detail }],
    });
  });
});

it("names in the close error what is not released and which cleanup failed", async () => {
  const owner = new Lifetime("session");
  owner.cleanup(() => ({ status: "unconfirmed" }), "worker");
  owner.cleanup(() => ({ status: "released", error: new FrameError("capacity", "the disk is full") }), "cache");
  const failure = closeFailure(await owner.close());
  expect(failure).toMatchObject({ code: "close_unconfirmed" });
  expect(failure!.message).toMatch(/release of worker is not confirmed; cleanup of cache failed: .*the disk is full/);
});

it("keeps only the start of a long failure text", async () => {
  const owner = new Lifetime("session");
  owner.cleanup(() => {
    throw "the answer was " + "x".repeat(100_000);
  });
  const [failure] = (await owner.close()).failures;
  expect(failure!.detail).toMatch(/^the answer was x+$/);
  expect(failure!.detail).toHaveLength(1024);
});

describe("exit observation", () => {
  it.each(callbackFailures)("isolates $name without changing release evidence", async ({ fail }) => {
    const owner = new Lifetime("observed resource");
    const failure = new Error("observer failed");
    const observations: CloseOutcome[] = [];
    const unhandled: unknown[] = [];
    const rejected = (error: unknown) => unhandled.push(error);
    process.on("unhandledRejection", rejected);
    try {
      const observe = (outcome: CloseOutcome) => {
        observations.push(outcome);
        return fail(failure);
      };
      owner.observeExit(observe);
      const exit = owner.beginClose();
      exit.subscribe(observe);
      const outcome = await owner.close();
      expect(() => owner.observeExit(observe)).not.toThrow();
      await new Promise<void>((resolve) => setImmediate(resolve));

      expect(unhandled).toEqual([]);
      expect(observations).toEqual([outcome, outcome, outcome]);
      expect(exit.outcome).toBe(outcome);
      expect(outcome).toMatchObject({ status: "released", failures: [] });
    } finally {
      process.off("unhandledRejection", rejected);
    }
  });

  it("does not make pending observations a resource-release dependency", async () => {
    const owner = new Lifetime("independent observers");
    const pending = Promise.withResolvers<void>();
    owner.observeExit(() => pending.promise);
    const exit = owner.beginClose();
    exit.subscribe(() => pending.promise);

    const outcome = await owner.close();
    expect(outcome.status).toBe("released");
    pending.reject(new Error("observer finished after release"));
    await new Promise<void>((resolve) => setImmediate(resolve));
    expect(exit.outcome).toBe(outcome);
    expect(outcome.failures).toEqual([]);
  });
});
