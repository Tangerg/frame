import { setImmediate } from "node:timers/promises";
import { describe, expect, it, onTestFinished, vi } from "vitest";
import { FrameError, Lifetime } from "@frame/sdk";
import { PROTOCOL, type ReadyReport } from "../protocol.generated.js";
import { askHost, ControlChannel } from "./control.js";
import { RealmError } from "./error.js";
import { HTTPControl, type HTTPControlOptions } from "./http.js";
import { idle } from "./runtime.test.fixture.js";

type Fetch = typeof globalThis.fetch;

const report: ReadyReport = { executionId: "execution", objects: [] };
const options = { endpoint: "http://localhost/control", credential: "realm-secret", maximumMessageBytes: 4096 };

function transport(fetch: Fetch, changes: Partial<HTTPControlOptions> = {}) {
  const lifetime = new Lifetime("control");
  onTestFinished(async () => void (await lifetime.close()));
  return { lifetime, control: new HTTPControl({ ...options, lifetime, fetch, ...changes }) };
}

describe("an authenticated control request", () => {
  it("carries the Realm credential and its protocol, but neither cookies nor redirects", async () => {
    const fetch = vi.fn<Fetch>(async () => Response.json(idle));
    const { control } = transport(fetch);
    expect(await control.request("poll", { after: "0" })).toEqual(idle);
    const [url, request] = fetch.mock.calls[0]!;
    expect(url).toBe(options.endpoint);
    expect(request).toMatchObject({
      method: "POST",
      redirect: "error",
      credentials: "omit",
      headers: { Authorization: "Bearer realm-secret" },
    });
    expect(JSON.parse(request!.body as string)).toEqual({ protocol: PROTOCOL, method: "poll", input: { after: "0" } });
  });

  it.each([false, true])("invokes the native fetch with its global receiver (explicit: %s)", async (explicit) => {
    const native = vi.fn(async function (this: unknown) {
      if (this !== globalThis) throw new TypeError("Illegal invocation");
      return Response.json(idle);
    });
    vi.stubGlobal("fetch", native);
    onTestFinished(() => void vi.unstubAllGlobals());
    const lifetime = new Lifetime("native transport");
    const control = new HTTPControl({ ...options, lifetime, ...(explicit ? { fetch: globalThis.fetch } : {}) });
    expect(await control.request("poll", {})).toEqual(idle);
    await lifetime.close();
  });

  it.each(["http://control.example/control", "http://10.0.0.1/control", "file:///control"])(
    "is not sent to %s, which would expose the credential",
    (endpoint) => {
      expect(() => transport(vi.fn<Fetch>(), { endpoint })).toThrow(TypeError);
    },
  );

  it("is not sent once its caller has cancelled it", async () => {
    const fetch = vi.fn<Fetch>();
    const { control } = transport(fetch);
    const reason = new Error("caller left");
    await expect(control.request("ready", report, AbortSignal.abort(reason))).rejects.toBe(reason);
    expect(fetch).not.toHaveBeenCalled();
  });

  it("is refused before transmission when it exceeds the message limit", async () => {
    const fetch = vi.fn<Fetch>();
    const { control } = transport(fetch, { maximumMessageBytes: 64 });
    const execution = new Lifetime("execution");
    execution.cleanup(() => setImmediate());
    const asking = askHost(execution, new ControlChannel(control), "ready", report);
    await expect(asking).rejects.toMatchObject({ code: "capacity" });
    expect(execution.exit?.outcome.status).toBe("released");
    expect(fetch).not.toHaveBeenCalled();
  });

  it("is cancelled and joined when its transport closes, which then accepts no other", async () => {
    const dispatched = Promise.withResolvers<AbortSignal>();
    const exited = Promise.withResolvers<void>();
    const fetch = vi.fn<Fetch>(async (_url, init) => {
      dispatched.resolve(init!.signal!);
      await exited.promise;
      throw init!.signal!.reason;
    });
    const { control } = transport(fetch);
    const requested = expect(control.request("poll", {})).rejects.toMatchObject({ code: "unavailable" });
    const signal = await dispatched.promise;
    const closed = vi.fn();
    const closing = control.close().then(closed);
    expect(signal.aborted).toBe(true);
    await setImmediate();
    expect(closed).not.toHaveBeenCalled();
    exited.resolve();
    await requested;
    await closing;
    const execution = new Lifetime("execution");
    const late = askHost(execution, new ControlChannel(control), "ready", report);
    await expect(late).rejects.toMatchObject({ code: "unavailable", cause: expect.any(FrameError) });
    expect(execution.closing).toBe(false);
    await execution.close();
    expect(fetch).toHaveBeenCalledOnce();
  });
});

describe("an answer to a control request", () => {
  const problem = (code: string) => Response.json({ code, message: "host decision" }, { status: 409 });

  it("is the frozen value that the method declares", async () => {
    const { control } = transport(async () => Response.json(idle));
    const answer = await control.request("poll", {});
    expect(Object.isFrozen(answer.plans)).toBe(true);
    const acknowledged = transport(async () => Response.json(null));
    await expect(acknowledged.control.request("ready", report)).resolves.toBeUndefined();
  });

  it("is a refusal only if the Host says so", async () => {
    const refused = transport(async () => problem("stale_binding"));
    await expect(refused.control.request("ready", report)).rejects.toEqual(
      new RealmError("stale_binding", "host decision"),
    );
    const unknown = transport(async () => problem("undeclared"));
    await expect(unknown.control.request("ready", report)).rejects.toMatchObject({ code: "outcome_unknown" });
  });

  const lost: [string, () => Response, RegExp][] = [
    [
      "is lost",
      () => {
        throw new FrameError("capacity", "local failure after dispatch");
      },
      /local failure after dispatch/,
    ],
    ["is not JSON", () => new Response("Bad Gateway", { status: 502 }), /status 502.+invalid JSON at offset 0/],
    [
      "exceeds the message limit",
      () => new Response("x".repeat(options.maximumMessageBytes + 1)),
      /more than 4096 bytes/,
    ],
    ["has another shape", () => Response.json({ decision: "accepted" }), /(ready|poll) response/],
  ];
  it.each(lost)("leaves a change unknown and a read unavailable when it %s", async (_name, answer, problem) => {
    const { control } = transport(async () => answer());
    const message = expect.stringMatching(problem);
    await expect(control.request("ready", report)).rejects.toMatchObject({ code: "outcome_unknown", message });
    await expect(control.request("poll", {})).rejects.toMatchObject({ code: "unavailable", message });
  });
});
