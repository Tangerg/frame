import { setImmediate } from "node:timers/promises";
import { describe, expect, it, vi } from "vitest";
import { contribution, defineUnit, optional, Service, type Cleanup, type Lifetime, type Unit } from "@frame/sdk";
import type { LocalPlan, PlannedUnit, RemoteImport } from "../protocol.generated.js";
import { RealmError } from "./error.js";
import { Runtime, type RuntimeOptions } from "./runtime.js";
import {
  additions,
  digest,
  files,
  fixture,
  hostControl,
  plan,
  reader,
  readerPlan,
  ref,
  type HostMethods,
} from "./runtime.test.fixture.js";

const portable = new Service<{ read(): string }>({ ...ref("documents.remote-files"), mode: "portable" });
const remote: RemoteImport = {
  source: { installationId: "remote", release: digest, unitId: "backend", export: "files", contract: portable.ref },
  token: "approved",
};
const text = new Service<{ text(): string }>(ref("documents.text"));

function owned() {
  const setup = vi.fn(() => ({}));
  return { setup, units: { owned: defineUnit({ id: "owned", imports: {}, exports: {}, setup }) } };
}

describe("admission of an approved plan", () => {
  it("runs nothing that the Host refuses and owes it the exit", async () => {
    const { setup, units } = owned();
    const f = fixture(units);
    f.host.admit.mockRejectedValueOnce(new RealmError("stale_binding", "plan is no longer current"));
    await expect(f.runtime.prepare(plan("stale", "owned"))).rejects.toMatchObject({ code: "stale_binding" });
    expect(setup).not.toHaveBeenCalled();
    await f.runtime.flush();
    expect(f.exits).toEqual([{ executionId: "stale" }]);
    await f.runtime.prepare(plan("current", "owned"));
    expect(setup).toHaveBeenCalledOnce();
    await f.runtime.close();
  });

  it("asks an unanswered admission again before anything runs", async () => {
    const { setup, units } = owned();
    const f = fixture(units);
    const original = plan("original", "owned");
    f.host.admit.mockRejectedValueOnce(new RealmError("outcome_unknown", "admission acknowledgement lost"));
    await expect(f.runtime.prepare(original)).rejects.toMatchObject({ code: "outcome_unknown" });
    expect(setup).not.toHaveBeenCalled();
    expect(await f.runtime.poll()).toEqual([original]);
    await f.runtime.prepare(original);
    expect(setup).toHaveBeenCalledOnce();
    const scope = { executionId: "original" };
    expect(f.host.admit.mock.calls.map(([name]) => name)).toEqual([scope, scope]);
    await f.runtime.close();
  });

  it("states the exit of an execution whose admission is still outstanding", async () => {
    const { setup, units } = owned();
    const f = fixture(units);
    const admission = Promise.withResolvers<void>();
    f.host.admit.mockReturnValueOnce(admission.promise);
    const preparing = f.runtime.prepare(plan("original", "owned"));
    const uncertain = expect(preparing).rejects.toMatchObject({ code: "outcome_unknown" });
    await f.runtime.close();
    await uncertain;
    expect(f.exits).toEqual([{ executionId: "original" }]);
    admission.resolve();
    await setImmediate();
    expect(setup).not.toHaveBeenCalled();
  });
});

describe("preparation of an admitted plan", () => {
  it("calls its adapters with their receiver", async () => {
    const f = fixture({});
    const provided = { read: () => "remote" };
    let imported: unknown;
    const definition = defineUnit({
      id: "consumer",
      imports: { files: portable },
      exports: {},
      setup({ imports }) {
        imported = imports.files;
        return {};
      },
    });
    class Options implements RuntimeOptions {
      readonly control = f.control;
      readonly #calls: string[] = [];

      get calls() {
        return this.#calls;
      }
      load(plan: LocalPlan) {
        this.#calls.push(plan.executionId);
        return definition;
      }
      remote({ token }: RemoteImport) {
        this.#calls.push(token);
        return provided;
      }
    }
    const options = new Options();
    const runtime = new Runtime(options);
    await runtime.prepare(plan("consumer", "consumer", { imports: [{ slot: "files", remote }] }));
    expect(imported).toBe(provided);
    expect(options.calls).toEqual(["consumer", "approved"]);
    await runtime.close();
  });

  it("binds each slot to the object that the Host chose for it", async () => {
    const comparison = defineUnit({
      id: "comparison",
      imports: { before: files, after: files },
      exports: { text },
      setup: ({ imports }) => ({ text: { text: () => `${imports.before.read()} -> ${imports.after.read()}` } }),
    });
    const f = fixture({ reader, comparison });
    await f.runtime.prepare(readerPlan("draft"));
    await f.runtime.prepare(readerPlan("final"));
    const [before, after] = [f.objects("draft")[0]!, f.objects("final")[0]!];
    await f.runtime.prepare(
      plan("comparison", "comparison", {
        exports: [{ name: "text", contract: text.ref }],
        imports: [
          { slot: "before", local: before },
          { slot: "after", local: after },
        ],
      }),
    );
    const use = await f.use("comparison");
    expect(await use.with(use.objects[0]!, text, (value) => value.text())).toBe("draft -> final");
    await f.runtime.close();
  });

  it("gives an optional slot without a provider its own undefined property", async () => {
    const names = ["__proto__", "constructor", "toString"];
    const setup = vi.fn(({ imports }: { imports: Readonly<Record<string, unknown>> }) => {
      expect(Object.keys(imports)).toEqual(names);
      expect(names.map((name) => imports[name])).toEqual([undefined, undefined, undefined]);
      return {};
    });
    const slots = Object.fromEntries(names.map((name) => [name, optional(files)]));
    const f = fixture({ consumer: defineUnit({ id: "consumer", imports: slots, exports: {}, setup }) });
    await f.runtime.prepare(
      plan("consumer", "consumer", { imports: names.map((slot) => ({ slot, absent: files.ref })) }),
    );
    expect(setup).toHaveBeenCalledOnce();
    await f.runtime.close();
  });

  const approvals: [string, (unit: PlannedUnit) => PlannedUnit, string][] = [
    [
      "another unit",
      (unit) => ({ ...unit, source: { ...unit.source, unitId: "other" } }),
      "declares the unit module, not other",
    ],
    [
      "fewer slots",
      (unit) => ({ ...unit, imports: unit.imports.slice(0, 1) }),
      "the Host did not approve the import maybe",
    ],
    [
      "more slots",
      (unit) => ({ ...unit, imports: [...unit.imports, { slot: "other", absent: portable.ref }] }),
      "unit module does not declare the import other",
    ],
    [
      "nothing for a required slot",
      (unit) => ({ ...unit, imports: [{ slot: "required", absent: portable.ref }, unit.imports[1]!] }),
      "unit module needs the import required, which has no provider",
    ],
    [
      "another contract for a slot",
      (unit) => ({ ...unit, imports: [unit.imports[0]!, { slot: "maybe", absent: files.ref }] }),
      "import maybe of the module has the contract documents.remote-files@1",
    ],
    [
      "another export",
      (unit) => ({ ...unit, exports: [{ name: "other", contract: files.ref }] }),
      "the Host did not approve the export files",
    ],
    [
      "another contract for an export",
      (unit) => ({ ...unit, exports: [{ name: "files", contract: portable.ref }] }),
      "export files of the module has the contract documents.files@1",
    ],
  ];
  it.each(approvals)("runs nothing of a module when the Host approved %s", async (_name, change, problem) => {
    const setup = vi.fn(() => ({ files: { read: () => "unapproved" } }));
    const open = vi.fn(() => ({}));
    const module = defineUnit({
      id: "module",
      imports: { required: portable, maybe: optional(portable) },
      exports: { files },
      setup,
    });
    const f = fixture({ module }, { remote: open });
    const { executionId, unit } = plan("module", "module", {
      exports: [{ name: "files", contract: files.ref }],
      imports: [
        { slot: "required", remote },
        { slot: "maybe", absent: portable.ref },
      ],
    });
    await expect(f.runtime.prepare({ executionId, unit: change(unit) })).rejects.toMatchObject({
      code: "contract_mismatch",
      message: expect.stringContaining(problem),
    });
    expect(open).not.toHaveBeenCalled();
    expect(setup).not.toHaveBeenCalled();
    await f.runtime.flush();
    expect(f.exits).toEqual([{ executionId }]);
    await f.runtime.close();
  });

  const service = { read: () => "service" };
  const member = contribution({ title: "member" }, { value: "member" });
  it.each([
    ["a missing service", { files: null, additions: member }, "no service for the export files"],
    ["a missing member", { files: service, additions: undefined }, "no metadata or no value for the export additions"],
    [
      "a member without a value",
      { files: service, additions: { ...member, value: undefined } },
      "no metadata or no value for the export additions",
    ],
    [
      "a member without metadata",
      { files: service, additions: { value: member.value } },
      "no metadata or no value for the export additions",
    ],
    ["an omitted export", { files: service }, "did not return the export additions"],
    ["an undeclared export", { files: service, additions: member, other: service }, "the undeclared export other"],
  ])("reports nothing to the Host when setup returns %s", async (_name, exported, problem) => {
    const f = fixture({
      author: defineUnit({
        id: "author",
        imports: {},
        exports: { files, additions },
        setup: () => exported as { files: typeof service; additions: typeof member },
      }),
    });
    const exports = [
      { name: "files", contract: files.ref },
      { name: "additions", contract: additions.ref },
    ];
    await expect(f.runtime.prepare(plan("author", "author", { exports }))).rejects.toMatchObject({
      code: "contract_mismatch",
      message: expect.stringContaining(problem),
    });
    expect(f.host.ready).not.toHaveBeenCalled();
    await f.runtime.flush();
    expect(f.exits).toEqual([{ executionId: "author" }]);
    await f.runtime.close();
  });

  it("reports what setup contributed under the metadata it had then", async () => {
    const metadata = { title: "original" };
    const f = fixture({
      author: defineUnit({
        id: "author",
        imports: {},
        exports: { additions },
        setup: () => ({ additions: contribution(metadata, { value: "member" }) }),
      }),
    });
    await f.runtime.prepare(plan("author", "author", { exports: [{ name: "additions", contract: additions.ref }] }));
    metadata.title = "changed";
    expect(f.reports).toEqual([
      {
        executionId: "author",
        objects: [{ export: "additions", objectId: expect.any(String), metadataJson: '{"title":"original"}' }],
      },
    ]);
    await f.runtime.close();
  });

  it("reports the same result again after a lost acknowledgement", async () => {
    const f = fixture({ reader });
    f.host.ready.mockImplementationOnce(async (report) => {
      f.reports.push(report);
      throw new RealmError("outcome_unknown", "ready acknowledgement lost");
    });
    await expect(f.runtime.prepare(readerPlan("reader"))).rejects.toMatchObject({ code: "outcome_unknown" });
    const use = await f.use("reader");
    await f.runtime.prepare(readerPlan("reader"));
    expect(f.reports).toEqual([f.reports[0], f.reports[0]]);
    expect(await use.with(use.objects[0]!, files, (value) => value.read())).toBe("reader");
    await f.runtime.close();
  });

  it("releases what it prepared once the Host refuses the result", async () => {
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
    f.host.ready.mockRejectedValueOnce(new RealmError("capacity", "ready report exceeds capacity"));
    await expect(f.runtime.prepare(plan("owned", "owned"))).rejects.toMatchObject({ code: "capacity" });
    expect(released).toHaveBeenCalledOnce();
    await f.runtime.flush();
    expect(f.exits).toEqual([{ executionId: "owned" }]);
    await f.runtime.close();
  });

  it("reports over the channel that replaced its original one", async () => {
    const started = Promise.withResolvers<void>();
    const finish = Promise.withResolvers<void>();
    const setup = vi.fn(async () => {
      started.resolve();
      await finish.promise;
      return {};
    });
    const f = fixture({ slow: defineUnit({ id: "slow", imports: {}, exports: {}, setup }) });
    const preparing = f.runtime.prepare(plan("slow", "slow"));
    await started.promise;
    const ready = vi.fn<HostMethods["ready"]>(async () => {});
    await f.runtime.reconnect(hostControl({ ...f.host, ready }));
    finish.resolve();
    await preparing;
    expect(setup).toHaveBeenCalledOnce();
    expect(f.host.ready).not.toHaveBeenCalled();
    expect(ready).toHaveBeenCalledExactlyOnceWith({ executionId: "slow", objects: [] }, expect.any(AbortSignal));
    await f.runtime.close();
  });

  it.each(["load", "remote", "setup"] as const)(
    "joins a pending %s callback before a fenced preparation exits",
    async (phase) => {
      const started = Promise.withResolvers<void>();
      const finish = Promise.withResolvers<void>();
      const released = vi.fn();
      const calls: string[] = [];
      const enter = async (name: typeof phase, lifetime: Lifetime) => {
        calls.push(name);
        if (name !== phase) return;
        lifetime.cleanup(released);
        started.resolve();
        await finish.promise;
      };
      const definition = defineUnit({
        id: "consumer",
        imports: { files: portable },
        exports: {},
        async setup({ lifetime }) {
          await enter("setup", lifetime);
          return {};
        },
      });
      const f = fixture(
        {},
        {
          async load(_plan, lifetime) {
            await enter("load", lifetime);
            return definition;
          },
          async remote(_binding, lifetime) {
            await enter("remote", lifetime);
            return {};
          },
        },
      );
      const preparing = f.runtime.prepare(plan("consumer", "consumer", { imports: [{ slot: "files", remote }] }));
      const ended = expect(preparing).rejects.toMatchObject({ code: "closed" });
      await started.promise;
      await f.fence({ executionId: "consumer" });
      expect(released).not.toHaveBeenCalled();
      await f.runtime.flush();
      expect(f.exits).toEqual([]);
      finish.resolve();
      await ended;
      expect(calls.at(-1)).toBe(phase);
      expect(released).toHaveBeenCalledOnce();
      expect(f.host.ready).not.toHaveBeenCalled();
      await f.runtime.flush();
      expect(f.exits).toEqual([{ executionId: "consumer" }]);
      await f.runtime.close();
    },
  );
});

describe("exit of an execution", () => {
  const passthrough = (setup: (lifetime: Lifetime) => void = () => {}) =>
    defineUnit({
      id: "consumer",
      imports: { source: files },
      exports: { text },
      setup({ imports, lifetime }) {
        setup(lifetime);
        return { text: { text: () => imports.source.read() } };
      },
    });
  const consumerPlan = (source: string) =>
    plan("consumer", "consumer", {
      exports: [{ name: "text", contract: text.ref }],
      imports: [{ slot: "source", local: source }],
    });

  it("states the exit of an execution that ends itself", async () => {
    let end!: () => void;
    const f = fixture({
      ending: defineUnit({
        id: "ending",
        imports: {},
        exports: {},
        setup({ lifetime }) {
          end = () => void lifetime.beginClose();
          return {};
        },
      }),
    });
    const original = plan("ending", "ending");
    await f.runtime.prepare(original);
    end();
    await setImmediate();
    f.listed.plans = [original];
    expect(await f.runtime.poll()).toEqual([]);
    await f.runtime.flush();
    expect(f.exits).toEqual([{ executionId: "ending" }]);
    await f.runtime.close();
  });

  it("loads no consumer of a provider that ended meanwhile", async () => {
    const units: Record<string, Unit> = { reader, consumer: passthrough() };
    const load = vi.fn(({ unit }: LocalPlan) => units[unit.module.path]!);
    const f = fixture({}, { load });
    await f.runtime.prepare(readerPlan("provider"));
    const admission = Promise.withResolvers<void>();
    f.host.admit.mockReturnValueOnce(admission.promise);
    const preparing = f.runtime.prepare(consumerPlan(f.objects("provider")[0]!));
    const refused = expect(preparing).rejects.toMatchObject({ code: "stale_binding" });
    await f.fence({ executionId: "provider" });
    await f.runtime.prepare(readerPlan("replacement"));
    admission.resolve();
    await refused;
    expect(load.mock.calls.map(([{ executionId }]) => executionId)).toEqual(["provider", "replacement"]);
    await f.runtime.flush();
    expect(f.exits).toEqual([{ executionId: "provider" }, { executionId: "consumer" }]);
    await f.runtime.close();
  });

  it("keeps a fenced provider serving until its consumer has exited", async () => {
    const f = fixture({ reader, consumer: passthrough() });
    await f.runtime.prepare(readerPlan("provider"));
    await f.runtime.prepare(consumerPlan(f.objects("provider")[0]!));
    const use = await f.use("consumer");
    await f.fence({ executionId: "provider" });
    expect(await use.with(use.objects[0]!, text, (value) => value.text())).toBe("provider");
    await f.runtime.flush();
    expect(f.exits).toEqual([]);
    await f.fence({ executionId: "provider" }, { executionId: "consumer" });
    await f.runtime.flush();
    expect(f.exits).toEqual([use.scope, { executionId: "consumer" }, { executionId: "provider" }]);
    await f.runtime.close();
  });

  it("holds back only the exits that depend on an unconfirmed release", async () => {
    let resource!: Cleanup;
    const failing = passthrough((lifetime) => {
      resource = lifetime.cleanup(() => {
        throw new Error("release was not observed");
      });
    });
    const f = fixture({ reader, consumer: failing });
    await f.runtime.prepare(readerPlan("provider"));
    await f.runtime.prepare(readerPlan("sibling"));
    await f.runtime.prepare(consumerPlan(f.objects("provider")[0]!));
    const sibling = await f.use("sibling");
    await f.fence({ executionId: "consumer" }, { executionId: "provider" });
    await f.runtime.flush();
    expect(f.exits).toEqual([]);
    expect(await sibling.with(sibling.objects[0]!, files, (value) => value.read())).toBe("sibling");
    resource.confirmReleased("the owner observed the release");
    await setImmediate();
    await f.runtime.flush();
    expect(f.exits).toEqual([{ executionId: "consumer" }, { executionId: "provider" }]);
    await f.runtime.close();
  });
});
