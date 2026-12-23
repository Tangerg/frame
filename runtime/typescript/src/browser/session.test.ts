import { afterEach, expect, test, vi } from "vitest";
import { connectRealm, type RealmTransport } from "./session.js";
import { authority, idle, realm } from "./runtime.test.fixture.js";

afterEach(() => {
  vi.useRealTimers();
});

const transport: RealmTransport = {
  endpoint: "http://localhost/frame/control",
  credential: "original",
  maximumMessageBytes: 4096,
  fetch: async (_url, init) => {
    const { input } = JSON.parse(init!.body as string) as { input: { after?: string } };
    if (input.after !== undefined) {
      const signal = init!.signal!;
      await new Promise((_resolve, reject) => signal.addEventListener("abort", () => reject(signal.reason)));
    }
    return Response.json(idle);
  },
};

function connect(original: RealmTransport, onError: (error: unknown) => void = () => {}) {
  return connectRealm({
    authority,
    realm,
    transport: original,
    modules: { maximumBytes: 64 },
    proofCapacity: 1,
    preparationCapacity: 1,
    remote() {
      throw Error("unexpected import");
    },
    onError,
  });
}

test("closing cancels a pending reconnect and joins its original fetch", async () => {
  const dispatched = Promise.withResolvers<AbortSignal>();
  const exited = Promise.withResolvers<void>();
  const session = connect(transport);
  const replacement = session.reconnect({
    ...transport,
    credential: "replacement",
    async fetch(_url, init) {
      dispatched.resolve(init!.signal!);
      await exited.promise;
      return Response.json(idle);
    },
  });
  const signal = await dispatched.promise;
  const interrupted = signal.aborted
    ? Promise.resolve()
    : new Promise<void>((resolve) => signal.addEventListener("abort", () => resolve(), { once: true }));
  const rejected = expect(replacement).rejects.toThrow();
  let closed = false;
  const closing = session.close().then(() => {
    closed = true;
  });
  try {
    await interrupted;
    expect(closed).toBe(false);
  } finally {
    exited.resolve();
    await Promise.all([closing, rejected]);
  }
  expect(session.connection).toBe("closed");
});

test("resumes polling over a replacement without waiting out the failed transport's retry delay", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout"] });
  const failed = Promise.withResolvers<unknown>();
  const held = Promise.withResolvers<void>();
  const session = connect(
    {
      ...transport,
      async fetch() {
        throw new Error("original transport failed");
      },
    },
    failed.resolve,
  );
  try {
    await failed.promise;
    expect(session.connection).toBe("paused");
    await session.reconnect({
      ...transport,
      fetch(url, init) {
        if ("after" in JSON.parse(init!.body as string).input) held.resolve();
        return transport.fetch!(url, init);
      },
    });
    expect(session.connection).toBe("connected");
    await held.promise;
  } finally {
    await session.close();
  }
});
