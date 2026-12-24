import { setImmediate } from "node:timers/promises";
import { describe, expect, it, vi } from "vitest";
import { contribution, defineUnit, Event, Point, type Cleanup } from "@frame/sdk";
import { expectCollected } from "../../../../scripts/testdata/retention.test.fixture.js";
import type { Poll } from "../protocol.generated.js";
import type { HostControl } from "./control.js";
import { RealmError } from "./error.js";
import { Runtime } from "./runtime.js";
import {
  aborted,
  files,
  fixture,
  hostControl,
  idle,
  plan,
  reader,
  readerPlan,
  ref,
  type HostMethods,
} from "./runtime.test.fixture.js";

describe("replacement of the control channel", () => {
  it("keeps the current one in charge until another has read the Realm", async () => {
    const f = fixture({});
    const projection = Promise.withResolvers<Poll>();
    const replacement = hostControl({ ...f.host, poll: vi.fn(f.host.poll).mockReturnValueOnce(projection.promise) });
    const reconnecting = f.runtime.reconnect(replacement);
    await f.runtime.poll();
    expect(f.runtime.channel.control).toBe(f.control);
    expect(f.runtime.connection).toBe("connected");
    projection.resolve(idle);
    expect(await reconnecting).toBe(f.control);
    const failure = new RealmError("unavailable", "replacement cannot read this Realm");
    await expect(f.runtime.reconnect(hostControl({ ...f.host, poll: () => Promise.reject(failure) }))).rejects.toBe(
      failure,
    );
    expect(f.runtime.channel.control).toBe(replacement);
    f.listed.plans = [plan("listed", "unit")];
    expect(await f.runtime.poll()).toEqual(f.listed.plans);
    await f.runtime.close();
  });

  it("refuses a control that serves another Realm", async () => {
    const f = fixture({ reader });
    await f.runtime.poll();
    await f.runtime.prepare(readerPlan("reader"));
    const foreign = hostControl({ ...f.host, poll: async () => ({ ...idle, realm: "another-window", sealed: true }) });
    await expect(f.runtime.reconnect(foreign)).rejects.toMatchObject({ code: "permission_denied" });
    expect(f.runtime.channel.control).toBe(f.control);
    expect(f.runtime.connection).toBe("connected");
    await f.use("reader");
    await f.runtime.close();
  });

  it("keeps the replacement that an ending poll's abort handler started", async () => {
    const f = fixture({});
    const connections: string[] = [];
    const replacement = hostControl(f.host);
    let reconnecting: Promise<HostControl> | undefined;
    f.host.poll.mockImplementationOnce((_request, signal) => {
      const reenter = () => {
        connections.push(f.runtime.connection);
        reconnecting = f.runtime.reconnect(replacement);
      };
      signal!.addEventListener("abort", reenter, { once: true });
      return aborted(signal!);
    });
    const polling = f.runtime.poll();
    f.runtime.disconnect();
    expect(await polling).toEqual([]);
    expect(connections).toEqual(["paused"]);
    await reconnecting;
    expect(f.runtime.channel.control).toBe(replacement);
    expect(f.runtime.connection).toBe("connected");
    await f.runtime.close();
  });

  it("dispatches only the latest replacement when a superseded one reenters", async () => {
    const f = fixture({});
    const middle = vi.fn<HostMethods["poll"]>(async () => idle);
    const latest = hostControl(f.host);
    let nested: Promise<HostControl> | undefined;
    const first = hostControl({
      ...f.host,
      poll(_request, signal) {
        signal!.addEventListener("abort", () => (nested = f.runtime.reconnect(latest)), { once: true });
        return aborted(signal!);
      },
    });
    const superseded = [f.runtime.reconnect(first), f.runtime.reconnect(hostControl({ ...f.host, poll: middle }))];
    await Promise.all(superseded.map((attempt) => expect(attempt).rejects.toMatchObject({ code: "unavailable" })));
    await nested;
    expect(middle).not.toHaveBeenCalled();
    expect(f.runtime.channel.control).toBe(latest);
    await f.runtime.close();
  });

  it.each([
    { decision: "closes", connection: "closed" },
    { decision: "disconnects", connection: "paused" },
  ])("keeps it $connection when what it has fenced $decision the Runtime", async ({ decision, connection }) => {
    let closing: Promise<void> | undefined;
    const f = fixture({
      reentrant: defineUnit({
        id: "reentrant",
        imports: {},
        exports: {},
        setup({ lifetime }) {
          const reenter = () => {
            if (decision === "closes") closing = f.runtime.close();
            else f.runtime.disconnect();
          };
          lifetime.signal.addEventListener("abort", reenter, { once: true });
          return {};
        },
      }),
    });
    await f.runtime.prepare(plan("reentrant", "reentrant"));
    f.listed.fences = [{ executionId: "reentrant" }];
    await f.runtime.reconnect(f.control);
    await closing;
    expect(f.runtime.connection).toBe(connection);
    await f.runtime.close();
    expect(f.exits).toEqual([{ executionId: "reentrant" }]);
  });
});

it("only settles what it runs once the Host has sealed the Realm", async () => {
  const f = fixture({ reader });
  await f.runtime.prepare(readerPlan("reader"));
  const use = await f.use("reader");
  f.host.poll.mockResolvedValue({ ...idle, sealed: true });
  expect(await f.runtime.poll()).toEqual([]);
  expect(f.runtime.connection).toBe("cleanupOnly");
  expect((await use.wait()).status).toBe("released");
  await f.runtime.reconnect(f.control);
  expect(f.runtime.connection).toBe("cleanupOnly");
  await expect(f.use("reader")).rejects.toMatchObject({ code: "unavailable" });
  await f.runtime.flushProofs();
  expect(f.exits).toEqual([use.scope, { executionId: "reader" }]);
  await f.runtime.close();
});

describe("closing a Runtime", () => {
  it("states an unacknowledged exit again over the channel that replaced a lost Host", async () => {
    const released = vi.fn();
    const f = fixture({
      owned: defineUnit({
        id: "owned",
        imports: {},
        exports: {},
        setup({ lifetime }) {
          lifetime.cleanup(released);
          return {};
        },
      }),
    });
    await f.runtime.prepare(plan("owned", "owned"));
    f.host.prove.mockRejectedValue(new RealmError("unavailable", "original Host is gone"));
    await expect(f.runtime.close()).rejects.toMatchObject({ code: "unavailable" });
    expect(f.runtime.pendingProofs).toEqual([{ executionId: "owned" }]);
    const prove = vi.fn<HostMethods["prove"]>(async () => {});
    const poll = async () => ({ ...idle, sealed: true });
    await f.runtime.reconnect(hostControl({ ...f.host, poll, prove }));
    expect(f.runtime.connection).toBe("closed");
    await f.runtime.close();
    expect(prove).toHaveBeenCalledExactlyOnceWith({ executionId: "owned" }, expect.any(AbortSignal));
    expect(released).toHaveBeenCalledOnce();
  });

  it("fails until every original resource has confirmed its release", async () => {
    let resource!: Cleanup;
    const f = fixture({
      reader,
      owned: defineUnit({
        id: "owned",
        imports: {},
        exports: {},
        setup({ lifetime }) {
          resource = lifetime.cleanup(() => ({ status: "unconfirmed" }), "preview window");
          return {};
        },
      }),
    });
    await f.runtime.prepare(readerPlan("reader"));
    await f.runtime.prepare(plan("owned", "owned"));
    await expect(f.runtime.close()).rejects.toMatchObject({
      code: "close_unconfirmed",
      message: "the release of preview window is not confirmed",
    });
    expect(f.exits).toEqual([{ executionId: "reader" }]);
    resource.confirmReleased("the owner observed the release");
    await setImmediate();
    await f.runtime.close();
    expect(f.exits).toEqual([{ executionId: "reader" }, { executionId: "owned" }]);
  });

  it("leaves nothing of the Realm behind the handles that an application still holds", async () => {
    const { handles, references } = await closedHandles();
    await expectCollected(references);
    expect(handles.exit.outcome.status).toBe("released");
    await expect(handles.use.with(handles.publication.object, files, () => {})).rejects.toMatchObject({
      code: "closed",
    });
    await expect(handles.publication.publish()).rejects.toMatchObject({ code: "closed" });
    await expect(handles.route.dispatch({ document: {} })).rejects.toMatchObject({ code: "closed" });
  });
});

async function closedHandles() {
  const allocate = () => ({ bytes: new Uint8Array(8 * 1024 * 1024) });
  const base = allocate();
  const added = allocate();
  const members = new Point<{ title: string }, ReturnType<typeof allocate>>(ref("documents.retention", "point"));
  const updates = new Event<{ document: object }>(ref("documents.retention-updated", "event"));
  const unexpected = async () => {
    throw new Error("unexpected retention request");
  };
  const acknowledge = async () => {};
  let objects: readonly string[] = [];
  // Vitest mocks keep every argument that they receive alive.
  const runtime = new Runtime({
    control: hostControl({
      poll: unexpected,
      admit: acknowledge,
      async ready(report) {
        objects = report.objects.map(({ objectId }) => objectId);
      },
      snapshot: unexpected,
      acquire: unexpected,
      publish: acknowledge,
      withdraw: unexpected,
      prove: acknowledge,
    }),
    proofCapacity: 8,
    load: () =>
      defineUnit({
        id: "author",
        imports: {},
        exports: { members, updates },
        setup: () => ({ members: contribution({ title: "base" }, base), updates: { document: base } }),
      }),
    remote: unexpected,
  });
  await runtime.prepare(
    plan("author", "author", {
      exports: [
        { name: "members", contract: members.ref },
        { name: "updates", contract: updates.ref },
      ],
    }),
  );
  const publication = runtime.publication("author", members, "added", contribution({ title: "added" }, added));
  await publication.publish();
  const acquired = { id: "use", owner: { executionId: "author" }, objects: [...objects, publication.object.objectId] };
  const use = await runtime.acquireFrom(async () => acquired);
  const route = runtime.route({ contract: updates.ref, use: use.scope }, updates, () => {});
  const exit = use.lifetime.beginClose();
  await runtime.close();
  return {
    handles: { use, exit, route, publication },
    references: { runtime: new WeakRef(runtime), base: new WeakRef(base), added: new WeakRef(added) },
  };
}
