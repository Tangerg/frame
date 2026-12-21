import { describe, expect, it, vi } from "vitest";
import { FrameError, Lifetime } from "@frame/sdk";
import { isControlRefusal } from "./control.js";
import { PROTOCOL, type LocalPlan, type ReadyReport } from "../protocol.generated.js";
import { HTTPControl } from "./http";
import { unit } from "./runtime.test.fixture.js";

const ready: ReadyReport = {
  operationId: "ready",
  authority: { id: "host", epoch: "1" },
  realm: "realm",
  execution: { id: "execution", generation: "1" },
  objects: [],
};
const emptyPoll = { authority: ready.authority, realm: ready.realm, revision: "0", plans: [], fences: [] };
function control(fetch: typeof globalThis.fetch, maximumMessageBytes = 4096) {
  const lifetime = new Lifetime("control");
  return {
    lifetime,
    control: new HTTPControl({
      endpoint: "http://localhost/control",
      credential: "realm-secret",
      maximumMessageBytes,
      lifetime,
      fetch,
    }),
  };
}

describe("authenticated control transport", () => {
  it.each(["before encoding", "during encoding"])(
    "refuses cancellation %s before invoking its transport",
    async (when) => {
      const fetch = vi.fn<typeof globalThis.fetch>(async () => Response.json({ decision: "accepted" }));
      const f = control(fetch);
      const stopping = new AbortController();
      const reason = new Error("original control request cancelled");
      const report = { ...ready };
      if (when === "before encoding") stopping.abort(reason);
      else
        Object.defineProperty(report, "operationId", {
          get() {
            stopping.abort(reason);
            return ready.operationId;
          },
        });
      await expect(f.control.ready(report, stopping.signal)).rejects.toBe(reason);
      expect(fetch).not.toHaveBeenCalled();
      await f.lifetime.close();
    },
  );

  it.each([false, true])("invokes native fetch with its global receiver (explicit: %s)", async (explicit) => {
    const lifetime = new Lifetime("native browser transport");
    const fetch = vi.fn(function (this: typeof globalThis) {
      if (this !== globalThis) throw new TypeError("Illegal invocation");
      return Promise.resolve(Response.json(emptyPoll));
    });
    vi.stubGlobal("fetch", fetch);
    try {
      const transport = new HTTPControl({
        endpoint: "http://localhost/control",
        credential: "realm-secret",
        maximumMessageBytes: 4096,
        lifetime,
        ...(explicit ? { fetch: globalThis.fetch } : {}),
      });
      await transport.poll({});
      expect(fetch).toHaveBeenCalledOnce();
    } finally {
      await lifetime.close();
      vi.unstubAllGlobals();
    }
  });

  it("sends the explicit realm credential and envelope without cookies or redirects", async () => {
    const fetch = vi.fn<typeof globalThis.fetch>(async () => Response.json(emptyPoll));
    const f = control(fetch);
    await f.control.poll({});
    const [url, request] = fetch.mock.calls[0]!;
    expect(url).toBe("http://localhost/control");
    expect(request).toMatchObject({
      method: "POST",
      redirect: "error",
      credentials: "omit",
      headers: { Authorization: "Bearer realm-secret" },
    });
    expect(JSON.parse(request!.body as string)).toEqual({ method: "poll", input: {} });
    expect(request!.signal).toBeInstanceOf(AbortSignal);
    expect(request!.signal!.aborted).toBe(false);
    await f.lifetime.close();
    expect(request!.signal!.aborted).toBe(true);
    await expect(f.control.poll({})).rejects.toMatchObject({ code: "closed" });
  });

  it("distinguishes closed transport admission from a local error after dispatch", async () => {
    const failure = new FrameError("capacity", "unrelated local capacity");
    const fetch = vi.fn<typeof globalThis.fetch>(async () => {
      throw failure;
    });
    const f = control(fetch);
    await expect(f.control.ready(ready)).rejects.toMatchObject({ code: "outcome_unknown", cause: failure });
    await f.lifetime.close();
    const refused = await f.control.ready(ready).catch((error: unknown) => error);
    expect(isControlRefusal(refused)).toBe(true);
    expect(refused).toMatchObject({ code: "closed", cause: expect.any(FrameError) });
    expect(fetch).toHaveBeenCalledOnce();
  });

  it("closes the original selection lease through the authenticated control port", async () => {
    const fetch = vi.fn<typeof globalThis.fetch>(async () => new Response("null"));
    const f = control(fetch);
    await f.control.closeSnapshot("original-snapshot");
    const request = fetch.mock.calls[0]![1]!;
    expect(JSON.parse(request.body as string)).toEqual({ method: "closeSnapshot", input: "original-snapshot" });
    expect(request.headers).toMatchObject({ Authorization: "Bearer realm-secret" });
    await f.lifetime.close();
  });

  it("sends the caller's snapshot identity and preserves an unknown capture outcome", async () => {
    const fetch = vi.fn<typeof globalThis.fetch>(async () => new Response("{"));
    const f = control(fetch);
    const capture = { operationId: "original-snapshot", points: ["document.previews"] };
    for (let attempt = 0; attempt < 2; attempt++)
      await expect(f.control.snapshot(capture)).rejects.toMatchObject({ code: "outcome_unknown" });
    for (const [, request] of fetch.mock.calls)
      expect(JSON.parse(request!.body as string)).toEqual({ method: "snapshot", input: capture });
    await f.lifetime.close();
  });

  it("treats a lost preparation admission response as an unknown mutation", async () => {
    const fetch = vi.fn<typeof globalThis.fetch>(async () => {
      throw new Error("response lost");
    });
    const f = control(fetch);
    const plan: LocalPlan = {
      protocol: PROTOCOL,
      approvalToken: "original-approval",
      authority: ready.authority,
      realm: ready.realm,
      execution: ready.execution,
      scopeId: "original-scope",
      scopeGeneration: "1",
      unit: unit("source", "reader", []),
    };
    await expect(f.control.admitPlan(plan)).rejects.toMatchObject({ code: "outcome_unknown" });
    expect(JSON.parse(fetch.mock.calls[0]![1]!.body as string)).toEqual({ method: "admitPlan", input: plan });
    await f.lifetime.close();
  });

  it("bounds both messages and preserves unknown mutation settlement on malformed responses", async () => {
    const fetch = vi.fn<typeof globalThis.fetch>(async () => new Response("x".repeat(128)));
    const f = control(fetch, 64);
    await expect(f.control.ready(ready)).rejects.toMatchObject({ code: "capacity" });
    expect(fetch).not.toHaveBeenCalled();
    await expect(f.control.poll({})).rejects.toMatchObject({ code: "unavailable" });
    const changed = control(vi.fn(async () => new Response("{")));
    await expect(changed.control.ready(ready)).rejects.toMatchObject({ code: "outcome_unknown" });
    await f.lifetime.close();
    await changed.lifetime.close();
  });

  it("joins in-flight fetches when the bootstrap transport owner closes", async () => {
    let started!: () => void;
    const entered = new Promise<void>((resolve) => {
      started = resolve;
    });
    const fetch = vi.fn<typeof globalThis.fetch>(
      (_url, options) =>
        new Promise<Response>((_resolve, reject) => {
          options!.signal!.addEventListener("abort", () => reject(options!.signal!.reason), { once: true });
          started();
        }),
    );
    const f = control(fetch);
    const request = expect(f.control.poll({})).rejects.toMatchObject({ code: "unavailable" });
    await entered;
    expect((await f.lifetime.close()).status).toBe("released");
    await request;
    expect(fetch).toHaveBeenCalledOnce();
  });
});
