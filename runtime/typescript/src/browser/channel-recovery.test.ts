import { once } from "node:events";
import { createServer } from "node:http";
import type { AddressInfo } from "node:net";
import { describe, expect, it, onTestFinished, vi } from "vitest";
import { defineUnit, Lifetime } from "@frame/sdk";
import type { ControlInputs, ExitScope, ReadyReport } from "../protocol.generated.js";
import type { RealmError } from "./error.js";
import { HTTPControl } from "./http.js";
import { ControlPump } from "./pump.js";
import { Runtime } from "./runtime.js";
import { files, idle, plan } from "./runtime.test.fixture.js";

interface Request {
  readonly method: keyof ControlInputs;
  readonly input: unknown;
}

const execution: ExitScope = { executionId: "execution" };
const use: ExitScope = { ...execution, useId: "use-1" };
const approved = plan("execution", "unit", { exports: [{ name: "files", contract: files.ref }] });
const acquisition = { owner: execution, reads: [], selections: [] };

const sends = (method: Request["method"]) => (request: Request) => request.method === method;
const admits = (useId?: string) => (request: Request) =>
  request.method === "admit" && (request.input as ExitScope).useId === useId;

/** Requests that are repeated until they are answered, and what a Runtime that closes meanwhile states. */
const lasting = [
  { name: "a read", is: sends("poll"), exits: [], withdrawals: [] },
  { name: "the admission of an execution", is: admits(), exits: [execution], withdrawals: [] },
  { name: "a ready report", is: sends("ready"), exits: [execution], withdrawals: [] },
  { name: "an exit", is: sends("prove"), exits: [use, use, execution], withdrawals: [] },
] as const;
/** Requests of an acquisition, which is given up instead. */
const acquiring = [
  { name: "an acquisition", is: sends("acquire"), exits: [execution], withdrawals: [{ slot: 0, turn: 1 }] },
  { name: "the admission of a Use", is: admits(use.useId), exits: [use, execution], withdrawals: [] },
] as const;
type Suspended = (typeof lasting | typeof acquiring)[number];

/** One Host behind two endpoints. The original one never answers the first of the suspended requests. */
async function recoveryFixture({ name, is }: Suspended) {
  const received: Request[] = [];
  const suspended = Promise.withResolvers<void>();
  const disconnected = Promise.withResolvers<void>();
  let held = false;
  let uses = 0;
  const reported = () => (received.find(({ method }) => method === "ready")!.input as ReadyReport).objects;
  const answers: Partial<Record<Request["method"], () => unknown>> = {
    poll: () => idle,
    acquire: () => ({ id: `use-${++uses}`, owner: execution, objects: reported().map(({ objectId }) => objectId) }),
  };
  const server = createServer(async (request, response) => {
    const { method, input } = JSON.parse((await request.setEncoding("utf8").toArray()).join("")) as Request;
    received.push({ method, input });
    if (request.url === "/original" && !held && is({ method, input })) {
      held = true;
      response.on("close", disconnected.resolve);
      suspended.resolve();
      return;
    }
    response.setHeader("Content-Type", "application/json");
    response.end(JSON.stringify(answers[method]?.() ?? null));
  });
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  const { port } = server.address() as AddressInfo;
  const connect = (path: string) =>
    new HTTPControl({
      endpoint: `http://127.0.0.1:${port}/${path}`,
      credential: "realm-secret",
      maximumMessageBytes: 65536,
      lifetime: new Lifetime(path),
    });
  const controls = [connect("original"), connect("replacement")] as const;
  const released = vi.fn();
  const setup = vi.fn(({ lifetime }: { lifetime: Lifetime }) => {
    lifetime.cleanup(released);
    return { files: { read: () => "original" } };
  });
  const runtime = new Runtime({
    control: controls[0],
    proofCapacity: 8,
    load: () => defineUnit({ id: "unit", imports: {}, exports: { files }, setup }),
    remote() {
      throw new Error("unexpected remote import");
    },
  });
  const pump = new ControlPump(runtime, { preparationCapacity: 1, onError: () => {} });
  onTestFinished(async () => {
    await Promise.all(controls.map((control) => control.close()));
    server.closeAllConnections();
    server.close();
    await once(server, "close");
  });

  async function reach(): Promise<() => Promise<unknown>> {
    if (name === "a read") return () => pump.synchronize();
    const prepare = () => runtime.prepare(approved);
    if (name === "the admission of an execution" || name === "a ready report") return prepare;
    await prepare();
    const acquire = () => runtime.acquire(acquisition);
    if (name !== "an exit") return acquire;
    await (await acquire()).close();
    return () => runtime.flushProofs();
  }
  const start = await reach();
  const outcome = start().then(
    () => "completed",
    (error: RealmError) => error.code,
  );
  await suspended.promise;
  return {
    runtime,
    pump,
    replacement: controls[1],
    /** How the work ended that waited for the suspended request. */
    outcome,
    again: start,
    disconnected: disconnected.promise,
    received: (is: Suspended["is"]) => received.filter(is).map(({ input }) => input),
    setup,
    released,
  };
}

describe("an unanswered control request", () => {
  it.each(lasting)("moves $name to the channel that replaces its own", async (suspended) => {
    const f = await recoveryFixture(suspended);
    await f.runtime.reconnect(f.replacement);
    await f.disconnected;
    const own = suspended.name === "a read" || suspended.name === "an exit";
    // Only the Runtime's own requests move by themselves. Other work reports that it can be asked for again.
    expect(await f.outcome).toBe(own ? "completed" : "outcome_unknown");
    await f.again();
    const [original, repeated] = f.received(suspended.is);
    expect(repeated).toEqual(original);
    expect(f.setup).toHaveBeenCalledTimes(suspended.name === "a read" ? 0 : 1);
    await f.pump.close();
    expect(f.runtime.pendingProofs).toEqual([]);
  });

  it.each(acquiring)("ends $name over the replacement, where its caller may acquire anew", async (suspended) => {
    const f = await recoveryFixture(suspended);
    await f.runtime.reconnect(f.replacement);
    await f.disconnected;
    expect(await f.outcome).toBe("outcome_unknown");
    await f.again();
    await f.runtime.flushProofs();
    expect(f.received(sends("withdraw"))).toEqual(suspended.withdrawals);
    // The execution still runs.
    expect(f.received(sends("prove"))).toEqual(suspended.exits.slice(0, -1));
    expect(f.setup).toHaveBeenCalledOnce();
    await f.pump.close();
    expect(f.runtime.pendingProofs).toEqual([]);
  });

  it.each([...lasting, ...acquiring])(
    "does not keep the Runtime from closing while it waits for $name",
    async (suspended) => {
      const f = await recoveryFixture(suspended);
      await f.pump.close();
      await f.outcome;
      await f.disconnected;
      expect(f.received(sends("prove"))).toEqual(suspended.exits);
      expect(f.received(sends("withdraw"))).toEqual(suspended.withdrawals);
      expect(f.released).toHaveBeenCalledTimes(f.setup.mock.calls.length);
      expect(f.runtime.pendingProofs).toEqual([]);
    },
  );
});
