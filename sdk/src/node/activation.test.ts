import { PassThrough } from "node:stream";
import { expect, it, onTestFinished } from "vitest";
import { Capability, defineProcessUnit, serve } from "./index.js";
import { Peer } from "./peer.js";
import { PROTOCOL, type Handlers } from "./contract.js";
import type { Lifetime } from "../lifetime.js";
import profile from "./wire-profile.generated.json" with { type: "json" };
import wire from "./wire.json" with { type: "json" };

const readings = new Capability({
  protocol: PROTOCOL,
  reference: "activation.readings",
  methods: [
    {
      name: "read",
      kind: "query",
      description: "",
      input: { type: "integer" },
      output: { type: "integer" },
    },
  ],
});

async function preparedUnit(
  activate: (lifetime: Lifetime) => Promise<void>,
  read: Handlers<typeof readings>["read"],
) {
  const input = new PassThrough();
  const output = new PassThrough();
  const serving = serve(
    defineProcessUnit({
      id: "activation-provider",
      imports: {},
      exports: { readings },
      setup({ lifetime, onActivate }) {
        onActivate(() => activate(lifetime));
        return { readings: { read } };
      },
    }),
    { input, output },
  );
  const host = new Peer(output, input);
  const running = host.run(async () => true);
  onTestFinished(async () => {
    host.stop(new Error("activation test completed"));
    await Promise.allSettled([serving, running]);
  });
  const signal = new AbortController().signal;
  await host.request(
    wire.methods.hello,
    { protocol: profile.protocol, maxFrameBytes: wire.maxFrameBytes },
    signal,
  );
  await host.request(wire.methods.prepare, { imports: {} }, signal);
  return { host, serving, input };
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
  const call = () =>
    host.request(
      wire.methods.call,
      { handle: "readings", member: "read", input: 7 },
      signal,
    );
  try {
    await expect(call()).rejects.toMatchObject({
      code: wire.errors.closed,
      outcomeUnknown: false,
    });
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
    const rejected = expect(activation).rejects.toMatchObject({
      code: wire.errors.unknown,
      outcomeUnknown: true,
    });
    const lifetime = await entered.promise;
    let closing: Promise<unknown> | undefined;
    if (close === "protocol close") {
      const sealed = new Promise<void>((resolve) => {
        lifetime.signal.addEventListener("abort", () => resolve(), {
          once: true,
        });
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

it("preserves cleanup failures in the close reply and the original server result", async () => {
  const { host, serving, input } = await preparedUnit(
    async (lifetime) => {
      lifetime.cleanup(() => ({
        status: "released",
        error: new Error("cleanup failed after releasing"),
      }));
    },
    (value) => value,
  );
  const signal = new AbortController().signal;
  await host.request(wire.methods.activate, {}, signal);
  const [reply] = await Promise.allSettled([
    host.request(wire.methods.close, {}, signal),
  ]);
  input.end();
  const [close] = await Promise.allSettled([serving]);

  expect(reply).toMatchObject({
    status: "rejected",
    reason: { code: wire.errors.unknown, outcomeUnknown: true },
  });
  expect(close).toMatchObject({
    status: "rejected",
    reason: {
      code: "close_failed",
      cause: {
        status: "released",
        failures: [{ phase: "cleanup", category: "exception" }],
      },
    },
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
  const activation = host
    .request(wire.methods.activate, {}, signal)
    .catch((error: unknown) => error);
  await cleaning.promise;
  try {
    const reply = await Promise.race([
      activation,
      new Promise((resolve) => setImmediate(resolve)),
    ]);
    expect(reply).toMatchObject({ code: wire.errors.unknown });
  } finally {
    release.resolve();
    await activation;
  }
  await expect(host.request(wire.methods.close, {}, signal)).resolves.toBe(
    true,
  );
});

it("returns a failed invocation to its caller without failing clean shutdown", async () => {
  const { host, serving, input } = await preparedUnit(
    async () => {},
    () => {
      throw new Error("request failed");
    },
  );
  const signal = new AbortController().signal;
  await host.request(wire.methods.activate, {}, signal);
  await expect(
    host.request(
      wire.methods.call,
      { handle: "readings", member: "read", input: 7 },
      signal,
    ),
  ).rejects.toMatchObject({ code: wire.errors.unknown });

  await expect(host.request(wire.methods.close, {}, signal)).resolves.toBe(
    true,
  );
  input.end();
  await expect(serving).resolves.toBeUndefined();
});
