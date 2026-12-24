import { afterEach, expect, test, vi } from "vitest";
import type { ControlInputs, Poll } from "../protocol.generated.js";
import { aborted, idle, plan } from "./runtime.test.fixture.js";
import { connectRealm, type RealmOptions, type RealmTransport } from "./session.js";

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

type Answer = (method: keyof ControlInputs, input: { after?: string }, signal: AbortSignal) => unknown;

function transport(answer: Answer = () => undefined): RealmTransport {
  return {
    endpoint: "http://localhost/frame/control",
    credential: "original",
    maximumMessageBytes: 4096,
    async fetch(_url, init) {
      const { method, input } = JSON.parse(init!.body as string);
      const answered = await answer(method, input, init!.signal!);
      if (answered !== undefined) return Response.json(answered);
      if (input.after !== undefined) await aborted(init!.signal!);
      return Response.json(method === "poll" ? idle : null);
    },
  };
}

function connect(original: RealmTransport, options: Partial<RealmOptions> = {}) {
  return connectRealm({
    transport: original,
    modules: { maximumBytes: 64 },
    proofCapacity: 1,
    preparationCapacity: 1,
    remote() {
      throw new Error("unexpected remote import");
    },
    onError() {},
    ...options,
  });
}

test("closing cancels a pending reconnect and joins its original fetch", async () => {
  const dispatched = Promise.withResolvers<AbortSignal>();
  const exited = Promise.withResolvers<Poll>();
  const session = connect(transport());
  const replacement = session.reconnect(
    transport((_method, _input, signal) => {
      dispatched.resolve(signal);
      return exited.promise;
    }),
  );
  const rejected = expect(replacement).rejects.toMatchObject({ code: "unavailable" });
  const signal = await dispatched.promise;
  const interrupted = aborted(signal).catch(() => {});
  const closed = vi.fn();
  const closing = session.close().then(closed);
  await interrupted;
  expect(closed).not.toHaveBeenCalled();
  exited.resolve(idle);
  await Promise.all([closing, rejected]);
  expect(session.connection).toBe("closed");
});

test("resumes reading over a replacement without waiting out the failed transport's retry delay", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout"] });
  const failed = Promise.withResolvers<unknown>();
  const held = Promise.withResolvers<void>();
  const session = connect(
    transport(() => {
      throw new Error("original transport failed");
    }),
    { onError: failed.resolve },
  );
  await failed.promise;
  expect(session.connection).toBe("paused");
  await session.reconnect(
    transport((_method, { after }) => {
      if (after !== undefined) held.resolve();
    }),
  );
  expect(session.connection).toBe("connected");
  await held.promise;
  await session.close();
});

test.each([
  ["leads to another origin", "https://other.example/unit.js", { code: "invalid_plan" }],
  ["does not exist", "/unit.js", { code: "unavailable", message: expect.stringContaining("status 404") }],
])("reports a module that %s", async (_name, path, problem) => {
  const requested: string[] = [];
  vi.stubGlobal("fetch", async (url: URL) => {
    requested.push(url.href);
    return new Response("not found", { status: 404 });
  });
  const reported = Promise.withResolvers<unknown>();
  const plans = [plan("execution", path)];
  const session = connect(
    transport((method, { after }) => (method === "poll" && after === undefined ? { ...idle, plans } : undefined)),
    { onError: reported.resolve },
  );
  expect(await reported.promise).toMatchObject(problem);
  expect(requested.filter((url) => !url.startsWith("http://localhost/"))).toEqual([]);
  await session.close();
});

test("releases the Realm when its seal fails and seals it again over the credential of a repeated close", async () => {
  const seal = vi.fn(async () => {});
  seal.mockRejectedValueOnce(new Error("seal was refused"));
  const resume = vi.fn(async () => transport());
  const session = connect(transport(), { seal, resume });
  await expect(session.close()).rejects.toThrow("seal was refused");
  expect(session.connection).toBe("closed");
  expect(resume).not.toHaveBeenCalled();
  await session.close();
  expect(resume).toHaveBeenCalledOnce();
  expect(seal).toHaveBeenCalledTimes(2);
});
