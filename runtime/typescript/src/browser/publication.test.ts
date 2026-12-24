import { setImmediate } from "node:timers/promises";
import { expect, it, vi } from "vitest";
import { contribution, defineUnit } from "@frame/sdk";
import type { CommandID } from "../protocol.generated.js";
import { RealmError } from "./error.js";
import { additions, fixture, plan } from "./runtime.test.fixture.js";

const read = (value: { value: string }) => value.value;

async function publicationFixture() {
  const f = fixture({
    author: defineUnit({
      id: "author",
      imports: {},
      exports: { additions },
      setup: () => ({ additions: contribution({ title: "base" }, { value: "base" }) }),
    }),
  });
  await f.runtime.prepare(plan("author", "author", { exports: [{ name: "additions", contract: additions.ref }] }));
  const add = () =>
    f.runtime.publication("author", additions, "added", contribution({ title: "added" }, { value: "added" }));
  const publication = add();
  const { objectId } = publication.object;
  return {
    ...f,
    add,
    publication,
    request: {
      command: { slot: 0, turn: 1 },
      executionId: "author",
      export: { name: "added", contract: additions.ref },
      objectId,
      metadataJson: '{"title":"added"}',
    },
    borrow: () => f.use("author", { objects: [objectId] }),
  };
}

it("publishes the same member again until the Host has answered", async () => {
  const f = await publicationFixture();
  f.host.publish.mockRejectedValueOnce(new RealmError("outcome_unknown", "publication acknowledgement lost"));
  await expect(f.publication.publish()).rejects.toMatchObject({ code: "outcome_unknown" });
  const use = await f.borrow();
  await f.publication.publish();
  expect(f.host.publish.mock.calls.map(([request]) => request)).toEqual([f.request, f.request]);
  expect(await use.with(f.publication.object, additions, read)).toBe("added");
  await f.runtime.close();
  await expect(f.publication.publish()).rejects.toMatchObject({ code: "closed" });
});

it("ends only the member that the Host refuses", async () => {
  const f = await publicationFixture();
  f.host.publish.mockRejectedValueOnce(new RealmError("invalid_plan", "export is already published"));
  await expect(f.publication.publish()).rejects.toMatchObject({ code: "invalid_plan" });
  await expect(f.publication.publish()).rejects.toMatchObject({ code: "closed" });
  await expect(f.borrow()).rejects.toMatchObject({ code: "stale_binding" });
  await f.add().publish();
  const base = await f.use("author");
  expect(await base.with(base.objects[0]!, additions, read)).toBe("base");
  await f.runtime.close();
});

it("keeps a withdrawn member for the Use that still borrows it", async () => {
  const f = await publicationFixture();
  await f.publication.publish();
  const use = await f.borrow();
  f.host.withdraw.mockRejectedValueOnce(new RealmError("outcome_unknown", "withdrawal acknowledgement lost"));
  await expect(f.publication.withdraw()).rejects.toMatchObject({ code: "outcome_unknown" });
  await (await f.borrow()).close();
  await f.publication.withdraw();
  await f.publication.withdraw();
  const { command } = f.request;
  expect(f.host.withdraw.mock.calls.map(([withdrawn]) => withdrawn)).toEqual([command, command]);
  expect(await use.with(f.publication.object, additions, read)).toBe("added");
  await expect(f.borrow()).rejects.toMatchObject({ code: "stale_binding" });
  await f.runtime.close();
});

it("lets a new member take the next turn only after the Host has withdrawn the original", async () => {
  const f = await publicationFixture();
  await f.publication.publish();
  f.host.withdraw.mockRejectedValueOnce(new RealmError("outcome_unknown", "withdrawal acknowledgement lost"));
  await expect(f.publication.withdraw()).rejects.toMatchObject({ code: "outcome_unknown" });
  await f.add().publish();
  await f.publication.withdraw();
  await setImmediate();
  await f.add().publish();
  const [original, meanwhile, next] = f.host.publish.mock.calls.map(([{ command }]) => command);
  expect(meanwhile!.slot).not.toBe(original!.slot);
  expect(next).toEqual({ slot: original!.slot, turn: original!.turn + 1 });
  await f.runtime.close();
});

it("takes no command for a member that its execution has no room for", async () => {
  const f = await publicationFixture();
  let members = 1;
  const fill = () => {
    for (; ; members++) f.add();
  };
  expect(fill).toThrow(expect.objectContaining({ code: "capacity" }));
  const select = vi.fn(async (_command: CommandID) => f.acquired("author"));
  await expect(f.runtime.acquireFrom(select)).rejects.toMatchObject({ code: "capacity" });
  expect(select.mock.calls).toEqual([[{ slot: members, turn: 1 }, expect.anything()]]);
  await f.runtime.close();
});

it("publishes only over a channel that has read the Realm", async () => {
  const f = await publicationFixture();
  f.runtime.disconnect();
  await expect(f.publication.publish()).rejects.toMatchObject({ code: "unavailable" });
  expect(f.host.publish).not.toHaveBeenCalled();
  await f.runtime.reconnect(f.control);
  await f.publication.publish();
  await f.runtime.close();
});

it("covers a member by the exit of its execution, whatever the Host still has to answer", async () => {
  const f = await publicationFixture();
  const reply = Promise.withResolvers<void>();
  f.host.publish.mockReturnValueOnce(reply.promise);
  const dropped = expect(f.publication.publish()).rejects.toMatchObject({ code: "closed" });
  await f.fence({ executionId: "author" });
  await dropped;
  reply.resolve();
  await setImmediate();
  await f.publication.withdraw();
  expect(f.host.withdraw).not.toHaveBeenCalled();
  expect(() => f.add()).toThrow(expect.objectContaining({ code: "stale_binding" }));
  await f.runtime.close();
  expect(f.exits).toEqual([{ executionId: "author" }]);
});
