import { once } from "node:events";
import { Agent, createServer, get } from "node:http";
import type { AddressInfo } from "node:net";
import { setImmediate } from "node:timers/promises";
import { describe, expect, it, vi } from "vitest";
import { defineUnit, Event } from "@frame/sdk";
import type { AcquiredUse, CommandID, ExitScope, RouteGrant } from "../protocol.generated.js";
import { RealmError } from "./error.js";
import {
  aborted,
  additions,
  files,
  fixture,
  hostControl,
  plan,
  reader,
  readerPlan,
  ref,
} from "./runtime.test.fixture.js";

const read = (value: { read(): string }) => value.read();

const request = (owner: ExitScope) => ({ owner, reads: [], selections: [] });

async function readerFixture() {
  const f = fixture({ reader });
  await f.runtime.prepare(readerPlan("reader"));
  return { ...f, execution: { executionId: "reader" } };
}

describe("acquisition of a Use", () => {
  it("lends what the Host acquired until the Use is closed", async () => {
    const f = await readerFixture();
    f.host.acquire.mockResolvedValueOnce(f.acquired("reader"));
    const use = await f.runtime.acquire(request(f.execution));
    expect(await use.with(use.objects[0]!, files, read)).toBe("reader");
    await use.close();
    await expect(use.with(use.objects[0]!, files, read)).rejects.toMatchObject({ code: "closed" });
    await f.runtime.close();
    expect(f.exits).toEqual([use.scope, f.execution]);
    expect(f.withdrawn).toEqual([]);
  });

  const failures: [string, () => Promise<AcquiredUse>][] = [
    ["its reply is lost", () => Promise.reject(new RealmError("outcome_unknown", "reply lost"))],
    ["the Host refuses it", () => Promise.reject(new RealmError("stale_binding", "choice has moved"))],
    ["the application fails", () => Promise.reject(new Error("document not found"))],
    ["its reply is malformed", async () => ({}) as AcquiredUse],
    ["nothing here runs its owner", async () => ({ id: "use", owner: { executionId: "unknown" }, objects: [] })],
  ];
  it.each(failures)("has the Host end a command when %s", async (_failure, select) => {
    const f = await readerFixture();
    const endpoint = vi.fn((_command: CommandID) => select());
    await expect(f.runtime.acquireFrom(endpoint)).rejects.toThrow();
    await f.runtime.flush();
    expect(f.withdrawn).toEqual([endpoint.mock.calls[0]![0]]);
    const use = await f.use("reader");
    await f.runtime.close();
    expect(f.exits).toEqual([use.scope, f.execution]);
  });

  it("gives a slot its next turn once it holds the Use, or else once the Host has ended the command", async () => {
    const f = await readerFixture();
    const endpoint = vi.fn(async (_command: CommandID) => f.acquired("reader"));
    endpoint.mockRejectedValueOnce(new RealmError("outcome_unknown", "reply lost"));
    await expect(f.runtime.acquireFrom(endpoint)).rejects.toMatchObject({ code: "outcome_unknown" });
    f.host.withdraw.mockRejectedValueOnce(new RealmError("outcome_unknown", "withdrawal acknowledgement lost"));
    await expect(f.runtime.flush()).rejects.toMatchObject({ code: "outcome_unknown" });
    for (let held = 0; held < 2; held++) {
      await f.runtime.acquireFrom(endpoint);
    }
    await f.runtime.flush();
    await f.runtime.acquireFrom(endpoint);
    const [lost, held, heldNext, lostNext] = endpoint.mock.calls.map(([command]) => command);
    expect(held!.slot).not.toBe(lost!.slot);
    expect(heldNext).toEqual({ slot: held!.slot, turn: held!.turn + 1 });
    expect(lostNext).toEqual({ slot: lost!.slot, turn: lost!.turn + 1 });
    await f.runtime.close();
  });

  it.each(["stale_binding", "outcome_unknown"] as const)(
    "states only the exit of a Use whose admission fails with %s",
    async (code) => {
      const f = await readerFixture();
      const sibling = await f.use("reader");
      f.host.admit.mockRejectedValueOnce(new RealmError(code, "not admitted"));
      await expect(f.use("reader", { id: "unadmitted" })).rejects.toMatchObject({ code });
      await f.runtime.flush();
      expect(f.exits).toEqual([{ ...f.execution, useId: "unadmitted" }]);
      expect(f.withdrawn).toEqual([]);
      expect(await sibling.with(sibling.objects[0]!, files, read)).toBe("reader");
      await f.runtime.close();
    },
  );

  it("ends a Use of an object that is no longer provided", async () => {
    const f = await readerFixture();
    const objects = [...f.objects("reader"), "withdrawn"];
    await expect(f.use("reader", { id: "stale", objects })).rejects.toMatchObject({ code: "stale_binding" });
    await f.runtime.flush();
    expect(f.exits).toEqual([{ ...f.execution, useId: "stale" }]);
    await f.runtime.close();
  });

  it("asks for nothing on behalf of an owner that has ended", async () => {
    const f = await readerFixture();
    const owner = await f.use("reader");
    await owner.close();
    for (const ended of [owner.scope, { executionId: "unknown" }]) {
      await expect(f.runtime.acquire(request(ended))).rejects.toMatchObject({ code: "stale_binding" });
    }
    expect(f.host.acquire).not.toHaveBeenCalled();
    await f.runtime.close();
  });

  it.each([
    { interruption: "its owner closes", code: "closed" },
    { interruption: "its channel is replaced", code: "outcome_unknown" },
  ])("drops a late reply and has the Host end its command once $interruption", async ({ interruption, code }) => {
    const f = await readerFixture();
    const owner = await f.use("reader");
    const dispatched = Promise.withResolvers<{ command: CommandID; signal: AbortSignal }>();
    const reply = Promise.withResolvers<AcquiredUse>();
    f.host.acquire.mockImplementationOnce(({ command }, signal) => {
      dispatched.resolve({ command, signal: signal! });
      return reply.promise;
    });
    const dropped = expect(f.runtime.acquire(request(owner.scope))).rejects.toMatchObject({ code });
    const { command, signal } = await dispatched.promise;
    if (interruption === "its owner closes") {
      expect((await owner.close()).status).toBe("released");
    } else {
      f.runtime.disconnect();
    }
    expect(signal.aborted).toBe(true);
    await dropped;
    reply.resolve(f.acquired("reader", { owner: owner.scope }));
    await f.runtime.close();
    expect(f.withdrawn).toEqual([command]);
    expect(f.exits).toEqual([owner.scope, f.execution]);
  });

  it.each(["acquire", "admit"] as const)(
    "has a closing Runtime settle what its %s request left open",
    async (method) => {
      const f = await readerFixture();
      const acquired = f.acquired("reader");
      const dispatched = Promise.withResolvers<void>();
      f.host.acquire.mockResolvedValue(acquired);
      f.host[method].mockImplementationOnce((_input: unknown, signal?: AbortSignal) => {
        dispatched.resolve();
        return aborted(signal!);
      });
      const dropped = expect(f.runtime.acquire(request(f.execution))).rejects.toMatchObject({
        code: "outcome_unknown",
      });
      await dispatched.promise;
      await f.runtime.close();
      await dropped;
      const [{ command }] = f.host.acquire.mock.calls[0]!;
      expect(f.withdrawn).toEqual(method === "acquire" ? [command] : []);
      const use = { ...f.execution, useId: acquired.id };
      expect(f.exits).toEqual(method === "acquire" ? [f.execution] : [use, f.execution]);
    },
  );

  it("has a closing Runtime end an acquisition whose owner has yet to be prepared", async () => {
    const f = fixture({});
    const dispatched = Promise.withResolvers<CommandID>();
    const acquiring = f.runtime.acquireFrom((command, signal) => {
      dispatched.resolve(command);
      return aborted(signal);
    });
    const dropped = expect(acquiring).rejects.toMatchObject({ code: "outcome_unknown" });
    const command = await dispatched.promise;
    await f.runtime.close();
    expect(f.withdrawn).toEqual([command]);
    await dropped;
  });

  it("leaves a connection for other requests while eight acquisitions wait on a two-socket origin", async () => {
    const f = await readerFixture();
    const pool = new Agent({ keepAlive: true, maxSockets: 2 });
    const first = Promise.withResolvers<void>();
    const prepared = Promise.withResolvers<void>();
    let active = 0;
    let peak = 0;
    const server = createServer((request, response) => {
      if (request.url === "/prepare") {
        prepared.resolve();
        response.end("ready");
        return;
      }
      if (request.url === "/other") {
        response.end("independent");
        return;
      }
      peak = Math.max(peak, ++active);
      first.resolve();
      void prepared.promise.then(() => {
        --active;
        response.end(JSON.stringify(f.acquired("reader", { id: request.url!.slice(1) })));
      });
    });
    server.listen(0, "127.0.0.1");
    await once(server, "listening");
    const { port } = server.address() as AddressInfo;
    const fetchText = async (path: string, signal?: AbortSignal): Promise<string> => {
      const deadline = AbortSignal.timeout(3000);
      const [response] = await once(
        get({
          host: "127.0.0.1",
          port,
          path,
          agent: pool,
          signal: signal ? AbortSignal.any([signal, deadline]) : deadline,
        }),
        "response",
      );
      let body = "";
      for await (const chunk of response.setEncoding("utf8")) {
        body += chunk;
      }
      return body;
    };
    const select = async (id: string, signal?: AbortSignal): Promise<AcquiredUse> =>
      JSON.parse(await fetchText(`/${id}`, signal));
    f.host.acquire.mockImplementation(({ command }, signal) => select(`host-${command.slot}`, signal));
    const acquiring = Promise.all(
      Array.from({ length: 8 }, (_, index) =>
        index % 2 === 0
          ? f.runtime.acquireFrom(({ slot }, signal) => select(`application-${slot}`, signal))
          : f.runtime.acquire(request(f.execution)),
      ),
    );
    try {
      await first.promise;
      expect(await fetchText("/other")).toBe("independent");
      expect(await fetchText("/prepare")).toBe("ready");
      expect(new Set((await acquiring).map(({ scope }) => scope.useId)).size).toBe(8);
      expect(peak).toBe(1);
    } finally {
      prepared.resolve();
      await Promise.allSettled([acquiring]);
      pool.destroy();
      const stopped = once(server, "close");
      server.close();
      server.closeAllConnections();
      await stopped;
      await f.runtime.close();
    }
  });
});

describe("work within a Use", () => {
  it("lends only what it borrows, under the contract it was borrowed by", async () => {
    const f = await readerFixture();
    await f.runtime.prepare(readerPlan("other"));
    const use = await f.use("reader");
    const other = await f.use("other");
    const work = vi.fn();
    await expect(use.with(other.objects[0]!, files, work)).rejects.toMatchObject({ code: "permission_denied" });
    await expect(use.with(use.objects[0]!, additions, work)).rejects.toMatchObject({ code: "permission_denied" });
    expect(work).not.toHaveBeenCalled();
    await f.runtime.close();
  });

  it("joins a delegated Use and its work before it exits", async () => {
    const f = await readerFixture();
    const owner = await f.use("reader");
    const delegated = await f.use("reader", { owner: owner.scope });
    const finish = Promise.withResolvers<void>();
    const working = delegated.with(delegated.objects[0]!, files, async (value) => {
      await finish.promise;
      return value.read();
    });
    const closing = owner.close();
    expect(delegated.lifetime.closing).toBe(true);
    await setImmediate();
    await f.runtime.flush();
    expect(f.exits).toEqual([]);
    finish.resolve();
    expect(await working).toBe("reader");
    expect((await closing).status).toBe("released");
    await f.runtime.flush();
    expect(f.exits).toEqual([delegated.scope, owner.scope]);
    await f.runtime.close();
  });

  it("ends only the Use that the Host has cancelled", async () => {
    const f = await readerFixture();
    const cancelled = await f.use("reader");
    const sibling = await f.use("reader");
    await f.fence(cancelled.scope);
    await f.runtime.flush();
    expect(f.exits).toEqual([cancelled.scope]);
    expect(await sibling.with(sibling.objects[0]!, files, read)).toBe("reader");
    await f.runtime.close();
  });

  it("finishes admitted work without its channel but starts none until a replacement has read the Realm", async () => {
    const f = await readerFixture();
    const use = await f.use("reader");
    const reference = use.objects[0]!;
    const finish = Promise.withResolvers<void>();
    const working = use.with(reference, files, async (value, signal) => {
      await finish.promise;
      signal.throwIfAborted();
      return value.read();
    });
    f.runtime.disconnect();
    const work = vi.fn();
    await expect(use.with(reference, files, work)).rejects.toMatchObject({ code: "unavailable" });
    finish.resolve();
    expect(await working).toBe("reader");
    const projection = Promise.withResolvers<Awaited<ReturnType<typeof f.host.poll>>>();
    const reconnecting = f.runtime.reconnect(hostControl({ ...f.host, poll: () => projection.promise }));
    await expect(use.with(reference, files, work)).rejects.toMatchObject({ code: "unavailable" });
    expect(work).not.toHaveBeenCalled();
    projection.resolve(await f.host.poll({}));
    await reconnecting;
    expect(await use.with(reference, files, read)).toBe("reader");
    await f.runtime.close();
  });
});

describe("native event route", () => {
  const updates = new Event<{ readonly document: object }>(ref("documents.updated", "event"));
  const emitter = defineUnit({
    id: "emitter",
    imports: {},
    exports: { updates },
    setup: () => ({ updates: { document: {} } }),
  });

  it("delivers payloads unchanged for as long as its Use is open", async () => {
    const f = fixture({ emitter });
    await f.runtime.prepare(plan("emitter", "emitter", { exports: [{ name: "updates", contract: updates.ref }] }));
    const use = await f.use("emitter");
    const listener = vi.fn();
    const route = f.runtime.route({ contract: updates.ref, use: use.scope }, updates, listener);
    const payload = { document: {} };
    await route.dispatch(payload);
    expect(listener.mock.calls[0]![0]).toBe(payload);
    f.runtime.disconnect();
    await expect(route.dispatch(payload)).rejects.toMatchObject({ code: "unavailable" });
    expect((await use.close()).status).toBe("released");
    await expect(route.dispatch(payload)).rejects.toMatchObject({ code: "closed" });
    expect(listener).toHaveBeenCalledOnce();
    await f.runtime.close();
  });

  it("carries only the approved event of a Use that is open here", async () => {
    const f = fixture({ emitter });
    await f.runtime.prepare(plan("emitter", "emitter", { exports: [{ name: "updates", contract: updates.ref }] }));
    const route = (grant: RouteGrant) => () => f.runtime.route(grant, updates, () => {});
    const approved = { contract: updates.ref, use: { executionId: "emitter", useId: "use" } };
    const stale = expect.objectContaining({ code: "stale_binding" });
    const admission = Promise.withResolvers<void>();
    f.host.admit.mockReturnValueOnce(admission.promise);
    const acquiring = f.use("emitter", { id: "use" });
    await setImmediate();
    expect(route(approved)).toThrow(stale);
    admission.resolve();
    const use = await acquiring;
    expect(route(approved)).not.toThrow();
    expect(route({ ...approved, contract: files.ref })).toThrow(expect.objectContaining({ code: "contract_mismatch" }));
    await use.close();
    expect(route(approved)).toThrow(stale);
    await f.runtime.close();
  });
});
