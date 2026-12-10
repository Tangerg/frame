import { expect, test } from "vitest";
import { connectRealm, type RealmTransport } from "./session.js";
import { authority, realm } from "./runtime.test.fixture.js";

test("closing cancels a pending reconnect and joins its original fetch", async () => {
  const dispatched = Promise.withResolvers<AbortSignal>();
  const exited = Promise.withResolvers<void>();
  const transport: RealmTransport = {
    endpoint: "http://localhost/frame/control",
    credential: "original",
    maximumMessageBytes: 4096,
    async fetch(_url, init) {
      const { input } = JSON.parse(init!.body as string) as { input: { after?: string } };
      if (input.after !== undefined) {
        const signal = init!.signal!;
        await new Promise((_resolve, reject) => signal.addEventListener("abort", () => reject(signal.reason)));
      }
      return Response.json({ authority, realm, revision: "0", plans: [], fences: [] });
    },
  };
  const session = connectRealm({
    authority,
    realm,
    transport,
    modules: { maximumBytes: 64 },
    proofCapacity: 1,
    preparationCapacity: 1,
    remote() {
      throw Error("unexpected import");
    },
    onError() {},
  });
  const replacement = session.reconnect({
    ...transport,
    credential: "replacement",
    async fetch(_url, init) {
      dispatched.resolve(init!.signal!);
      await exited.promise;
      return Response.json({ authority, realm, mode: "revalidated", executions: [] });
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
