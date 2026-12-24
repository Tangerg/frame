import { once } from "node:events";
import { expect, it, onTestFinished } from "vitest";
import { Capability } from "./index.js";
import { connectUnit, prepareUnit } from "./session.test.fixture.js";
import { PROTOCOL, type Handlers } from "./contract.js";
import { DEFAULT_LIFETIME_WORK } from "../author.generated.js";
import type { Lifetime } from "../lifetime.js";
import { wire } from "./profile.generated.js";

const readings = new Capability({
  protocol: PROTOCOL,
  reference: "activation.readings",
  methods: [{ name: "read", kind: "query", description: "", input: { type: "integer" }, output: { type: "integer" } }],
});

async function preparedUnit(activate: (lifetime: Lifetime) => Promise<void>, read: Handlers<typeof readings>["read"]) {
  return prepareUnit({
    id: "activation-provider",
    imports: {},
    exports: { readings },
    setup({ lifetime, onActivate }) {
      onActivate(() => activate(lifetime));
      return { readings: { read } };
    },
  });
}

it("admits exported calls only after the original activation completes", async () => {
  const entered = Promise.withResolvers<void>();
  const finish = Promise.withResolvers<void>();
  onTestFinished(() => finish.resolve());
  let calls = 0;
  const { host } = await preparedUnit(
    async () => {
      entered.resolve();
      await finish.promise;
    },
    (value) => {
      calls++;
      return value;
    },
  );
  const signal = new AbortController().signal;
  const activation = host.request(wire.methods.activate, {}, signal);
  await entered.promise;
  const call = () => host.request(wire.methods.call, { handle: "readings", member: "read", input: 7 }, signal);
  try {
    await expect(call()).rejects.toMatchObject({ code: wire.errors.closed, outcomeUnknown: false });
    expect(calls).toBe(0);
  } finally {
    finish.resolve();
    await activation;
  }
  await expect(call()).resolves.toBe(7);
  expect(calls).toBe(1);
});

it.each(["protocol close", "original lifetime"])(
  "cannot acknowledge activation after %s closes admission",
  async (close) => {
    const entered = Promise.withResolvers<Lifetime>();
    const finish = Promise.withResolvers<void>();
    onTestFinished(() => finish.resolve());
    const { host } = await preparedUnit(
      async (lifetime) => {
        entered.resolve(lifetime);
        await finish.promise;
      },
      (value) => value,
    );
    const signal = new AbortController().signal;
    const activation = host.request(wire.methods.activate, {}, signal);
    const rejected = expect(activation).rejects.toMatchObject({ code: wire.errors.unknown, outcomeUnknown: true });
    const lifetime = await entered.promise;
    let closing: Promise<unknown> | undefined;
    if (close === "protocol close") {
      const sealed = new Promise<void>((resolve) => {
        lifetime.signal.addEventListener("abort", () => resolve(), { once: true });
      });
      closing = host.request(wire.methods.close, {}, signal);
      await sealed;
    } else {
      lifetime.beginClose();
    }
    finish.resolve();
    await rejected;
    if (closing) await expect(closing).resolves.toBe(true);
  },
);

it("reports a failed cleanup to the log and to the caller of serve, and not to the Host", async () => {
  const { host, serving, input, logged } = await preparedUnit(
    async (lifetime) => {
      lifetime.cleanup(() => ({ status: "released", error: new Error("cleanup failed after releasing") }));
    },
    (value) => value,
  );
  const signal = new AbortController().signal;
  await host.request(wire.methods.activate, {}, signal);
  const [reply] = await Promise.allSettled([host.request(wire.methods.close, {}, signal)]);
  input.end();
  const [close] = await Promise.allSettled([serving]);

  expect(reply).toMatchObject({ status: "rejected", reason: { code: wire.errors.unknown, outcomeUnknown: true } });
  expect((reply as PromiseRejectedResult).reason.message).not.toContain("cleanup failed");
  expect(close).toMatchObject({
    status: "rejected",
    reason: {
      code: "close_failed",
      message: expect.stringContaining("cleanup of resource failed: Error: cleanup failed after releasing"),
    },
  });
  expect(logged).toEqual([{ message: "close failed:", cause: expect.objectContaining({ code: "close_failed" }) }]);
});

it("answers close when its background work ends with an error", async () => {
  const { host, signal, input, serving, logged } = await connectUnit({
    id: "interrupted-work",
    imports: {},
    exports: {},
    setup({ onActivate }) {
      onActivate(({ start }) => {
        start(async (closing) => {
          await once(closing, "abort");
          throw closing.reason;
        });
      });
      return {};
    },
  });
  await expect(host.request(wire.methods.close, {}, signal)).rejects.toMatchObject({
    code: wire.errors.unknown,
    message: expect.stringContaining("the log of the side that ran it has the reason"),
  });
  input.end();
  await expect(serving).rejects.toMatchObject({ code: "close_failed" });
  expect(logged).toEqual([{ message: "close failed:", cause: expect.objectContaining({ code: "close_failed" }) }]);
});

it("rejects with the problem of the connection and with the cleanup that failed after it", async () => {
  const { host, signal, input, serving } = await preparedUnit(
    async (lifetime) => {
      lifetime.cleanup(() => ({ status: "released", error: new Error("cleanup failed after releasing") }));
    },
    (value) => value,
  );
  await host.request(wire.methods.activate, {}, signal);
  input.write("no message\n");
  await expect(serving).rejects.toMatchObject({
    errors: [
      expect.objectContaining({ message: expect.stringContaining("invalid JSON") }),
      expect.objectContaining({ code: "close_failed" }),
    ],
  });
});

it("reports the activation failure while the original cleanup is still running", async () => {
  const cleaning = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  onTestFinished(() => release.resolve());
  const { host } = await preparedUnit(
    async (lifetime) => {
      lifetime.cleanup(async () => {
        cleaning.resolve();
        await release.promise;
      });
      throw new Error("activation failed after staging a resource");
    },
    (value) => value,
  );
  const signal = new AbortController().signal;
  const activation = host.request(wire.methods.activate, {}, signal).catch((error: unknown) => error);
  await cleaning.promise;
  try {
    const reply = await Promise.race([activation, new Promise((resolve) => setImmediate(resolve))]);
    expect(reply).toMatchObject({ code: wire.errors.unknown });
  } finally {
    release.resolve();
    await activation;
  }
  await expect(host.request(wire.methods.close, {}, signal)).resolves.toBe(true);
});

it("logs why a call failed, tells its caller only that it did, and still closes cleanly", async () => {
  const cause = new Error("the sensor is offline");
  const { host, serving, input, logged } = await preparedUnit(
    async () => {},
    () => {
      throw cause;
    },
  );
  const signal = new AbortController().signal;
  await host.request(wire.methods.activate, {}, signal);
  await expect(
    host.request(wire.methods.call, { handle: "readings", member: "read", input: 7 }, signal),
  ).rejects.toMatchObject({ code: wire.errors.unknown, message: expect.not.stringContaining("sensor") });
  expect(logged).toEqual([{ message: "method read of readings failed:", cause }]);

  await expect(host.request(wire.methods.close, {}, signal)).resolves.toBe(true);
  input.end();
  await expect(serving).resolves.toBeUndefined();
});

it("leaves the prepared unit available when its lifetime cannot admit activation", async () => {
  let life!: Lifetime;
  let activations = 0;
  const { host, signal } = await prepareUnit({
    id: "activation-capacity",
    imports: {},
    exports: {},
    setup({ lifetime, onActivate }) {
      life = lifetime;
      onActivate(() => {
        activations++;
      });
      return {};
    },
  });
  const drain = Promise.withResolvers<void>();
  const busy = Array.from({ length: DEFAULT_LIFETIME_WORK }, () => life.withWork(() => drain.promise));
  try {
    await expect(host.request(wire.methods.activate, {}, signal)).rejects.toMatchObject({
      code: wire.errors.capacity,
      outcomeUnknown: false,
    });
    expect(activations).toBe(0);
  } finally {
    drain.resolve();
    await Promise.all(busy);
  }
  await expect(host.request(wire.methods.activate, {}, signal)).resolves.toBe(true);
  expect(activations).toBe(1);
});
