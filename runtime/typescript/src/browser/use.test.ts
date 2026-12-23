import { once } from "node:events";
import { Agent, createServer, get } from "node:http";
import type { AddressInfo } from "node:net";
import { setImmediate } from "node:timers/promises";
import { describe, expect, it, vi } from "vitest";
import { defineUnit, Event } from "@frame/sdk";
import type { AcquiredUse, AcquireRequest, ExitScope } from "../protocol.generated.js";
import { RealmError } from "./error.js";
import { additions, files, fixture, hostControl, plan, reader, readerPlan, ref } from "./runtime.test.fixture.js";

const read = (value: { read(): string }) => value.read();

const request = (operationId: string, owner: ExitScope): AcquireRequest => ({
  operationId,
  owner,
  reads: [],
  selections: [],
});

/** A Runtime in which "reader" provides one object. */
async function readerFixture() {
  const f = fixture({ reader });
  await f.runtime.prepare(readerPlan("reader"));
  return { ...f, execution: { executionId: "reader" } };
}

describe("acquisition of a Use", () => {
  it("opens one Use however often its acquisition is asked for or accepted", async () => {
    const f = await readerFixture();
    const acquired = f.acquired("reader");
    f.host.acquire.mockRejectedValueOnce(new RealmError("outcome_unknown", "reply lost")).mockResolvedValue(acquired);
    const original = request("operation", f.execution);
    await expect(f.runtime.acquire(original)).rejects.toMatchObject({ code: "outcome_unknown" });
    const [use, accepted] = await Promise.all([f.runtime.acquire(original), f.runtime.accept(acquired)]);
    expect(accepted).toBe(use);
    expect(f.host.acquire.mock.calls.map(([input]) => input)).toEqual([original, original]);
    expect(await use.with(use.objects[0]!, files, read)).toBe("reader");
    await use.close();
    expect(await f.runtime.accept(acquired)).toBe(use);
    await expect(use.with(use.objects[0]!, files, read)).rejects.toMatchObject({ code: "closed" });
    await f.runtime.flushProofs();
    expect(f.exits).toEqual([use.scope]);
    await f.runtime.close();
  });

  it("asks an unanswered admission again under the name of the same Use", async () => {
    const f = await readerFixture();
    const acquired = f.acquired("reader");
    const scope = { ...f.execution, useId: acquired.id };
    f.host.admit.mockClear();
    f.host.admit.mockRejectedValueOnce(new RealmError("outcome_unknown", "admission acknowledgement lost"));
    await expect(f.runtime.accept(acquired)).rejects.toMatchObject({ code: "outcome_unknown" });
    expect(f.runtime.pendingProofs).toEqual([]);
    const use = await f.runtime.accept(acquired);
    expect(await use.with(use.objects[0]!, files, read)).toBe("reader");
    expect(f.host.admit.mock.calls.map(([name]) => name)).toEqual([scope, scope]);
    await f.runtime.close();
  });

  it("ends only the Use that the Host refuses", async () => {
    const f = await readerFixture();
    const refused = f.acquired("reader");
    f.host.admit.mockRejectedValueOnce(new RealmError("stale_binding", "use is no longer current"));
    await expect(f.runtime.accept(refused)).rejects.toMatchObject({ code: "stale_binding" });
    expect(f.runtime.pendingProofs).toEqual([{ ...f.execution, useId: refused.id }]);
    const use = await f.runtime.accept(f.acquired("reader"));
    expect(await use.with(use.objects[0]!, files, read)).toBe("reader");
    await f.runtime.close();
  });

  it("ends a Use of an object that is no longer provided", async () => {
    const f = await readerFixture();
    const acquired = f.acquired("reader", { objects: [...f.objects("reader"), "withdrawn"] });
    await expect(f.runtime.accept(acquired)).rejects.toMatchObject({ code: "stale_binding" });
    await setImmediate();
    expect(f.runtime.pendingProofs).toEqual([{ ...f.execution, useId: acquired.id }]);
    await f.runtime.close();
  });

  it("asks for nothing on behalf of an owner that has ended", async () => {
    const f = await readerFixture();
    const owner = await f.runtime.accept(f.acquired("reader"));
    await owner.close();
    for (const ended of [owner.scope, { executionId: "unknown" }])
      await expect(f.runtime.acquire(request("late", ended))).rejects.toMatchObject({ code: "stale_binding" });
    expect(f.host.acquire).not.toHaveBeenCalled();
    await f.runtime.close();
  });

  it.each([
    { interruption: "its owner closes", code: "closed" },
    { interruption: "its channel is replaced", code: "outcome_unknown" },
  ])("leaves a late reply to the exit of its owner once $interruption", async ({ interruption, code }) => {
    const f = await readerFixture();
    const owner = await f.runtime.accept(f.acquired("reader"));
    const dispatched = Promise.withResolvers<AbortSignal>();
    const reply = Promise.withResolvers<AcquiredUse>();
    f.host.acquire.mockImplementationOnce((_request, signal) => {
      dispatched.resolve(signal!);
      return reply.promise;
    });
    const acquiring = f.runtime.acquire(request("late", owner.scope));
    const dropped = expect(acquiring).rejects.toMatchObject({ code });
    const signal = await dispatched.promise;
    if (interruption === "its owner closes") expect((await owner.close()).status).toBe("released");
    else f.runtime.disconnect();
    expect(signal.aborted).toBe(true);
    await dropped;
    reply.resolve(f.acquired("reader", { owner: owner.scope }));
    await f.runtime.close();
    expect(f.exits).toEqual([owner.scope, f.execution]);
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
      for await (const chunk of response.setEncoding("utf8")) body += chunk;
      return body;
    };
    const select = async (id: string, signal?: AbortSignal): Promise<AcquiredUse> =>
      JSON.parse(await fetchText(`/${id}`, signal));
    f.host.acquire.mockImplementation(({ operationId }, signal) => select(operationId, signal));
    const acquiring = Promise.all(
      Array.from({ length: 8 }, (_, index) =>
        index % 2 === 0
          ? f.runtime.acquireFrom((signal) => select(`application-${index}`, signal))
          : f.runtime.acquire(request(`operation-${index}`, f.execution)),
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
    const use = await f.runtime.accept(f.acquired("reader"));
    const other = await f.runtime.accept(f.acquired("other"));
    const work = vi.fn();
    await expect(use.with(other.objects[0]!, files, work)).rejects.toMatchObject({ code: "permission_denied" });
    await expect(use.with(use.objects[0]!, additions, work)).rejects.toMatchObject({ code: "permission_denied" });
    expect(work).not.toHaveBeenCalled();
    await f.runtime.close();
  });

  it("joins a delegated Use and its work before it exits", async () => {
    const f = await readerFixture();
    const owner = await f.runtime.accept(f.acquired("reader"));
    const delegated = await f.runtime.accept(f.acquired("reader", { owner: owner.scope }));
    const finish = Promise.withResolvers<void>();
    const working = delegated.with(delegated.objects[0]!, files, async (value) => {
      await finish.promise;
      return value.read();
    });
    const closing = owner.close();
    expect(delegated.lifetime.closing).toBe(true);
    await setImmediate();
    expect(f.runtime.pendingProofs).toEqual([]);
    finish.resolve();
    expect(await working).toBe("reader");
    expect((await closing).status).toBe("released");
    expect(f.runtime.pendingProofs).toEqual([delegated.scope, owner.scope]);
    await f.runtime.close();
  });

  it("ends only the Use that the Host has cancelled", async () => {
    const f = await readerFixture();
    const cancelled = await f.runtime.accept(f.acquired("reader"));
    const sibling = await f.runtime.accept(f.acquired("reader"));
    await f.fence(cancelled.scope);
    expect(f.runtime.pendingProofs).toEqual([cancelled.scope]);
    expect(await sibling.with(sibling.objects[0]!, files, read)).toBe("reader");
    await f.runtime.close();
  });

  it("finishes admitted work without its channel but starts none until a replacement has read the Realm", async () => {
    const f = await readerFixture();
    const use = await f.runtime.accept(f.acquired("reader"));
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
    f.host.admit.mockClear();
    const use = f.acquired("emitter");
    const listener = vi.fn();
    await expect(f.runtime.route({ contract: files.ref, use }, updates, listener)).rejects.toMatchObject({
      code: "contract_mismatch",
    });
    expect(f.host.admit).not.toHaveBeenCalled();
    const route = await f.runtime.route({ contract: updates.ref, use }, updates, listener);
    const payload = { document: {} };
    await route.dispatch(payload);
    expect(listener.mock.calls[0]![0]).toBe(payload);
    f.runtime.disconnect();
    await expect(route.dispatch(payload)).rejects.toMatchObject({ code: "unavailable" });
    expect((await route.close()).status).toBe("released");
    await expect(route.dispatch(payload)).rejects.toMatchObject({ code: "closed" });
    expect(listener).toHaveBeenCalledOnce();
    expect(f.runtime.pendingProofs).toEqual([{ executionId: "emitter", useId: use.id }]);
    await f.runtime.close();
  });
});
