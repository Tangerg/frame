import { Agent, createServer, get } from "node:http";
import { once } from "node:events";
import { describe, expect, it, vi } from "vitest";
import {
  contribution,
  FrameError,
  Lifetime,
  optional,
  defineUnit,
  Event,
  Point,
  Service,
  type Cleanup,
} from "../index.js";
import {
  type CloseProof,
  type Import,
  type LocalPlan,
  type PlanAdmission,
  type Poll,
  type PublicationRequest,
  type PublicationResult,
  type ReconnectResult,
  type UseGrant,
} from "../protocol.generated.js";
import { Runtime, type RuntimeOptions } from "./runtime";
import type { HostControl } from "./control";
import { HTTPControl } from "./http";

import {
  digest,
  authority,
  realm,
  ref,
  files,
  preview,
  additions,
  unit,
  plan,
  fixture,
} from "./runtime.test.fixture.js";

it("joins a pending manual revalidation before polling its replacement channel", async () => {
  const f = fixture({});
  const reply = Promise.withResolvers<ReconnectResult>();
  const replacement: HostControl = {
    ...f.control,
    reconnect: vi.fn<HostControl["reconnect"]>(() => reply.promise),
    poll: vi.fn<HostControl["poll"]>(async () => ({
      authority,
      realm,
      plans: [],
      fences: [],
    })),
  };
  const schedule = vi.fn<(plans: readonly LocalPlan[]) => void>();
  const reconnecting = f.runtime.reconnect(replacement);
  const polling = f.runtime.poll(schedule);
  reply.resolve({ authority, realm, mode: "revalidated", executions: [] });
  await Promise.all([reconnecting, polling]);
  expect(f.control.reconnect).not.toHaveBeenCalled();
  expect(f.control.poll).not.toHaveBeenCalled();
  expect(replacement.reconnect).toHaveBeenCalledOnce();
  expect(replacement.poll).toHaveBeenCalledOnce();
  expect(schedule).toHaveBeenCalledExactlyOnceWith([]);
  expect(f.runtime.connection).toBe("connected");
  await f.runtime.close();
});

it("joins a pending revalidation when its control adapter reenters polling", async () => {
  const f = fixture({});
  const schedule = vi.fn<(plans: readonly LocalPlan[]) => void>();
  let polling: Promise<void> | undefined;
  const replacement: HostControl = {
    ...f.control,
    reconnect: vi.fn<HostControl["reconnect"]>(async () => {
      polling = f.runtime.poll(schedule);
      return { authority, realm, mode: "revalidated", executions: [] };
    }),
  };
  await f.runtime.reconnect(replacement);
  await polling;
  expect(f.control.reconnect).not.toHaveBeenCalled();
  expect(replacement.reconnect).toHaveBeenCalledOnce();
  expect(schedule).toHaveBeenCalledExactlyOnceWith([]);
  expect(f.runtime.connection).toBe("connected");
  await f.runtime.close();
});

it("retains the current revalidation after a retired channel finishes", async () => {
  const f = fixture({});
  const oldReply = Promise.withResolvers<ReconnectResult>();
  vi.mocked(f.control.reconnect).mockReturnValueOnce(oldReply.promise);
  f.runtime.disconnect();
  const oldSchedule = vi.fn<(plans: readonly LocalPlan[]) => void>();
  const oldPolling = f.runtime.poll(oldSchedule);
  const currentReply = Promise.withResolvers<ReconnectResult>();
  const replacement: HostControl = {
    ...f.control,
    reconnect: vi.fn<HostControl["reconnect"]>(() => currentReply.promise),
  };
  const reconnecting = f.runtime.reconnect(replacement);
  oldReply.resolve({ authority, realm, mode: "revalidated", executions: [] });
  await oldPolling;
  const schedule = vi.fn<(plans: readonly LocalPlan[]) => void>();
  const polling = f.runtime.poll(schedule);
  currentReply.resolve({
    authority,
    realm,
    mode: "revalidated",
    executions: [],
  });
  await Promise.all([reconnecting, polling]);
  expect(f.control.reconnect).toHaveBeenCalledOnce();
  expect(replacement.reconnect).toHaveBeenCalledOnce();
  expect(oldSchedule).not.toHaveBeenCalled();
  expect(schedule).toHaveBeenCalledExactlyOnceWith([]);
  expect(f.runtime.connection).toBe("connected");
  await f.runtime.close();
});

it("captures runtime callbacks once with their original class receiver", async () => {
  const dependency = new Service<{ read(): string }>({
    ...files.ref,
    mode: "portable",
  });
  const remoteValue = { read: () => "original proxy" };
  let imported: unknown;
  const definition = defineUnit({
    id: "consumer",
    imports: { dependency },
    exports: {},
    setup({ imports }) {
      imported = imports.dependency;
      return {};
    },
  });
  const f = fixture({});
  class Options implements RuntimeOptions {
    readonly reads = {
      authority: 0,
      realm: 0,
      control: 0,
      capacity: 0,
      load: 0,
      remote: 0,
    };
    readonly loaded: string[] = [];
    readonly resolved: string[] = [];
    readonly #definition = definition;
    readonly #remoteValue = remoteValue;

    get authority() {
      this.reads.authority++;
      return authority;
    }
    get realm() {
      this.reads.realm++;
      return realm;
    }
    get control() {
      this.reads.control++;
      return f.control;
    }
    get proofCapacity() {
      return ++this.reads.capacity === 1 ? 2 : 0;
    }
    get load() {
      this.reads.load++;
      return this.#load;
    }
    get remote() {
      this.reads.remote++;
      return this.#remote;
    }
    #load(plan: LocalPlan) {
      this.loaded.push(plan.unit.module.path);
      return this.#definition;
    }
    #remote(binding: Import) {
      this.resolved.push(binding.slot);
      return this.#remoteValue;
    }
  }
  const options = new Options();
  const runtime = new Runtime(options);
  const replaced = vi.fn(() => {
    throw new Error("replacement callback must not run");
  });
  Object.defineProperties(options, {
    load: { value: replaced },
    remote: { value: replaced },
  });
  try {
    await runtime.prepare(
      plan(
        "original",
        unit(
          "consumer",
          "consumer",
          [],
          [
            {
              slot: "dependency",
              kind: "remote",
              contract: dependency.ref,
              remote: {
                token: "approved",
                source: {
                  installationId: "provider",
                  release: digest,
                  unitId: "provider",
                  export: "dependency",
                  contract: dependency.ref,
                },
              },
            },
          ],
        ),
      ),
    );
    expect(imported).toBe(remoteValue);
    expect(options.loaded).toEqual(["consumer"]);
    expect(options.resolved).toEqual(["dependency"]);
    expect(options.reads).toEqual({
      authority: 1,
      realm: 1,
      control: 1,
      capacity: 1,
      load: 1,
      remote: 1,
    });
    expect(replaced).not.toHaveBeenCalled();
  } finally {
    await runtime.close();
    await f.runtime.close();
  }
});

it("cannot reopen admission when capturing a reconnection reply closes the Runtime", async () => {
  const f = fixture({});
  let closing: ReturnType<Runtime["close"]> | undefined;
  vi.mocked(f.control.reconnect).mockResolvedValueOnce({
    authority,
    get realm() {
      closing ??= f.runtime.close();
      return realm;
    },
    mode: "revalidated",
    executions: [],
  });
  await expect(f.runtime.reconnect(f.control)).rejects.toMatchObject({
    code: "unavailable",
  });
  await closing;
  expect(f.runtime.connection).toBe("closed");
});

it("cannot schedule plans when capturing a poll reply closes the Runtime", async () => {
  const f = fixture({ reader });
  const original = plan(
    "original",
    unit("source", "reader", [{ name: "files", contract: files.ref }]),
  );
  let closing: ReturnType<Runtime["close"]> | undefined;
  vi.mocked(f.control.poll).mockResolvedValueOnce({
    authority,
    realm,
    get plans() {
      closing ??= f.runtime.close();
      return [original];
    },
    fences: [],
  });
  const schedule = vi.fn();
  await f.runtime.poll(schedule);
  await closing;
  expect(schedule).not.toHaveBeenCalled();
  expect(f.runtime.connection).toBe("closed");
});

it("keeps concurrent executions of one installed unit bound to their own objects", async () => {
  const definition = defineUnit({
    id: "provider",
    imports: {},
    exports: { files },
    setup: ({ configuration }) => ({
      files: { read: () => String(configuration) },
    }),
  });
  const f = fixture({ provider: definition });
  const admitted = Promise.withResolvers<PlanAdmission>();
  const requested = Promise.withResolvers<void>();
  vi.mocked(f.control.admitPlan).mockImplementationOnce(() => {
    requested.resolve();
    return admitted.promise;
  });
  const slowPlan = plan(
    "slow",
    unit(
      "shared",
      "provider",
      [{ name: "files", contract: files.ref }],
      [],
      "slow",
    ),
  );
  const preparing = f.runtime.prepare(slowPlan);
  await requested.promise;
  await expect(
    f.runtime.prepare({ ...slowPlan, scopeGeneration: "2" }),
  ).rejects.toMatchObject({ code: "stale_binding" });
  const original = await f.runtime.prepare(
    plan(
      "original",
      unit(
        "shared",
        "provider",
        [{ name: "files", contract: files.ref }],
        [],
        "original",
      ),
    ),
  );
  admitted.resolve({
    authority,
    realm,
    execution: slowPlan.execution,
    decision: "admitted",
  });
  const slow = await preparing;
  const slowUse = await f.runtime.accept(f.grant("slow", slow.objects));
  expect(
    await slowUse.with(slow.objects[0]!, files, (value) => value.read()),
  ).toBe("slow");
  expect(slow.objects[0]!.export.instanceId).toBe(slow.identity.id);
  await slowUse.close();
  const use = await f.runtime.accept(f.grant("original", original.objects));
  expect(
    await use.with(original.objects[0]!, files, (value) => value.read()),
  ).toBe("original");
  expect([...f.ready.keys()]).toEqual(["original", "slow"]);
  await use.close();
  await f.runtime.close();
});

it("retries the original withdrawal after retiring its publication observation", async () => {
  const contributor = defineUnit({
    id: "contributor",
    imports: {},
    exports: { additions },
    setup: () => ({
      additions: contribution({ title: "base" }, { value: "base" }),
    }),
  });
  const f = fixture({ contributor });
  const execution = await f.runtime.prepare(
    plan(
      "original",
      unit("contributor", "contributor", [
        { name: "additions", contract: additions.ref },
      ]),
    ),
  );
  vi.mocked(f.control.publish).mockResolvedValueOnce({ decision: "unknown" });
  const publication = await f.runtime.publish(
    execution.identity,
    additions,
    "dynamic",
    { title: "dynamic" },
    { value: "owned" },
  );
  const observed = Promise.withResolvers<PublicationResult>();
  vi.mocked(f.control.publication).mockReturnValueOnce(observed.promise);
  const withdrawing = publication.withdraw().catch((error) => error);
  const replacement: HostControl = {
    ...f.control,
    withdraw: vi.fn<HostControl["withdraw"]>(async () => ({
      decision: "accepted",
    })),
  };
  await f.runtime.reconnect(replacement);
  const accepted: PublicationResult = {
    decision: "accepted",
    publication: {
      id: "original-publication",
      operationId: publication.operationId,
      revision: "1",
      object: publication.object,
    },
  };
  expect(await withdrawing).toMatchObject({ code: "outcome_unknown" });
  vi.mocked(replacement.publication).mockResolvedValueOnce(accepted);
  expect((await publication.withdraw()).decision).toBe("accepted");
  observed.resolve(accepted);
  expect(f.control.withdraw).not.toHaveBeenCalled();
  expect(replacement.withdraw).toHaveBeenCalledExactlyOnceWith(
    {
      authority,
      publicationId: "original-publication",
    },
    expect.any(AbortSignal),
  );
  await f.runtime.close();
});

it.each(["request failure", "malformed acknowledgement"] as const)(
  "retains an observable publication after an uncertain %s",
  async (phase) => {
    const contributor = defineUnit({
      id: "contributor",
      imports: {},
      exports: { additions },
      setup: () => ({
        additions: contribution({ title: "base" }, { value: "base" }),
      }),
    });
    const f = fixture({ contributor });
    const execution = await f.runtime.prepare(
      plan(
        "original",
        unit("contributor", "contributor", [
          { name: "additions", contract: additions.ref },
        ]),
      ),
    );
    const thrown = new Error("acknowledgement lost");
    if (phase === "request failure") {
      vi.mocked(f.control.publish).mockRejectedValueOnce(thrown);
    } else {
      vi.mocked(f.control.publish).mockResolvedValueOnce({
        get decision(): "unknown" {
          throw thrown;
        },
      });
    }
    const publication = await f.runtime.publish(
      execution.identity,
      additions,
      "dynamic",
      { title: "dynamic" },
      { value: "owned" },
    );
    expect(publication.outcome.decision).toBe("unknown");
    const use = await f.runtime.accept(
      f.grant("original", [publication.object]),
    );
    expect(
      await use.with(publication.object, additions, (value) => value.value),
    ).toBe("owned");
    await use.close();
    expect((await f.runtime.close())[0]?.status).toBe("released");
    await expect(publication.withdraw()).rejects.toMatchObject({
      code: "closed",
    });
  },
);

it.each(["load", "remote"] as const)(
  "joins the unit's pending %s callback before releasing its resources",
  async (phase) => {
    const started = Promise.withResolvers<void>();
    const finish = Promise.withResolvers<void>();
    const released = vi.fn();
    const setup = vi.fn(() => ({}));
    const dependency = new Service({ ...files.ref, mode: "portable" });
    const definition = defineUnit({
      id: "consumer",
      imports: { dependency },
      exports: {},
      setup,
    });
    const { control } = fixture({});
    const prepareResource = async (owner: Lifetime) => {
      owner.cleanup(released, "preparing resource");
      started.resolve();
      await finish.promise;
    };
    const runtime = new Runtime({
      authority,
      realm,
      control,
      proofCapacity: 2,
      load: async (_plan, owner) => {
        if (phase === "load") await prepareResource(owner);
        return definition;
      },
      remote: async (binding, owner) => {
        // Admission narrows the kind, so the approved source needs no assertion.
        expect(binding.remote.source.export).toBe("dependency");
        if (phase === "remote") await prepareResource(owner);
        return {};
      },
    });
    const preparing = runtime.prepare(
      plan(
        "original",
        unit(
          "consumer",
          "consumer",
          [],
          [
            {
              slot: "dependency",
              kind: "remote",
              contract: dependency.ref,
              remote: {
                token: "approved",
                source: {
                  installationId: "provider",
                  release: digest,
                  unitId: "provider",
                  export: "dependency",
                  contract: dependency.ref,
                },
              },
            },
          ],
        ),
      ),
    );
    const rejected = expect(preparing).rejects.toMatchObject({
      code: "unavailable",
    });
    await started.promise;
    const closing = runtime.close();
    try {
      await new Promise<void>((resolve) => setImmediate(resolve));
      expect(released).not.toHaveBeenCalled();
      expect(control.prove).not.toHaveBeenCalled();
    } finally {
      finish.resolve();
      await rejected;
      await closing;
    }
    expect(released).toHaveBeenCalledOnce();
    expect(setup).not.toHaveBeenCalled();
    expect(control.prove).toHaveBeenCalledOnce();
  },
);

const reader = defineUnit({
  id: "reader",
  imports: {},
  exports: { files },
  setup: ({ configuration }) => ({
    files: { read: () => configuration as string },
  }),
});
const viewer = defineUnit({
  id: "viewer",
  imports: { source: files, destination: files },
  exports: { preview },
  setup: ({ imports }) => ({
    preview: {
      text: () => `${imports.source.read()}:${imports.destination.read()}`,
    },
  }),
});

function previewPlan(id: string): LocalPlan {
  return plan(
    id,
    unit(
      `${id}-view`,
      "viewer",
      [{ name: "preview", contract: preview.ref }],
      [
        {
          slot: "source",
          kind: "local",
          contract: files.ref,
          local: {
            instanceId: `${id}-source`,
            name: "files",
            contract: files.ref,
          },
        },
        {
          slot: "destination",
          kind: "local",
          contract: files.ref,
          local: {
            instanceId: `${id}-destination`,
            name: "files",
            contract: files.ref,
          },
        },
      ],
    ),
  );
}

async function preparePreview(runtime: Runtime, id: string) {
  for (const slot of ["source", "destination"]) {
    const instance = `${id}-${slot}`;
    await runtime.prepare(
      plan(
        instance,
        unit(
          instance,
          "reader",
          [{ name: "files", contract: files.ref }],
          [],
          `${id}:${slot}`,
        ),
      ),
    );
  }
  return runtime.prepare(previewPlan(id));
}

describe("approved browser execution", () => {
  it("installs the original admission before a control adapter can reenter preparation", async () => {
    const setup = vi.fn(() => ({}));
    const f = fixture({
      owned: defineUnit({ id: "owned", imports: {}, exports: {}, setup }),
    });
    const original = plan("original", unit("original-unit", "owned", []));
    let reentered: Promise<unknown> | undefined;
    vi.mocked(f.control.admitPlan).mockImplementationOnce(async () => {
      reentered = f.runtime.prepare(original);
      return {
        authority,
        realm,
        execution: original.execution,
        decision: "admitted",
      };
    });
    const execution = await f.runtime.prepare(original);
    expect(await reentered).toBe(execution);
    expect(f.control.admitPlan).toHaveBeenCalledOnce();
    expect(setup).toHaveBeenCalledOnce();
    await f.runtime.close();
  });

  it("captures one admission decision before advancing the original execution", async () => {
    const setup = vi.fn(() => ({}));
    const f = fixture({
      owned: defineUnit({ id: "owned", imports: {}, exports: {}, setup }),
    });
    const original = plan("original", unit("original-unit", "owned", []));
    let reads = 0;
    vi.mocked(f.control.admitPlan).mockResolvedValueOnce({
      authority,
      realm,
      execution: original.execution,
      get decision() {
        return ++reads === 1 ? "admitted" : "settled";
      },
    });
    const execution = await f.runtime.prepare(original);
    expect(execution.identity).toEqual(original.execution);
    expect(f.runtime.pendingProofs).toEqual([]);
    expect(reads).toBe(1);
    expect(setup).toHaveBeenCalledOnce();
    expect(f.control.ready).toHaveBeenCalledOnce();
    await f.runtime.close();
  });

  it("cannot settle the pending owner with another execution's admission result", async () => {
    const setup = vi.fn(() => ({}));
    const f = fixture(
      { owned: defineUnit({ id: "owned", imports: {}, exports: {}, setup }) },
      1,
    );
    const original = plan("original", unit("original-unit", "owned", []));
    vi.mocked(f.control.admitPlan).mockResolvedValueOnce({
      authority,
      realm,
      execution: { id: "different", generation: "1" },
      decision: "notAdmitted",
    });
    await expect(f.runtime.prepare(original)).rejects.toMatchObject({
      code: "outcome_unknown",
    });
    await expect(
      f.runtime.prepare(plan("other", unit("other-unit", "owned", []))),
    ).rejects.toMatchObject({ code: "capacity" });
    vi.mocked(f.control.admitPlan).mockResolvedValueOnce({
      authority,
      realm,
      execution: original.execution,
      decision: "cleanupRequired",
    });
    await f.runtime.close();
    expect(f.proofs.size).toBe(1);
    expect(setup).not.toHaveBeenCalled();
  });

  it.each(["notAdmitted", "settled"] as const)(
    "cancels the unstarted reservation after the Host reports %s",
    async (decision) => {
      const setup = vi.fn(() => ({}));
      const definition = defineUnit({
        id: "owned",
        imports: {},
        exports: {},
        setup,
      });
      const f = fixture({ owned: definition }, 1);
      const original = plan("original", unit("original-unit", "owned", []));
      vi.mocked(f.control.admitPlan).mockResolvedValueOnce({
        authority,
        realm,
        execution: original.execution,
        decision,
      });
      await expect(f.runtime.prepare(original)).rejects.toMatchObject({
        code: "stale_binding",
      });
      expect(setup).not.toHaveBeenCalled();
      expect(f.runtime.pendingProofs).toEqual([]);
      await f.runtime.prepare(plan("next", unit("next-unit", "owned", [])));
      expect(setup).toHaveBeenCalledOnce();
      await f.runtime.close();
      expect(f.proofs.size).toBe(1);
      expect([...f.proofs.values()][0]!.execution.id).toBe("next");
    },
  );

  it("owns an admission before dispatch and joins its late result during shutdown", async () => {
    const setup = vi.fn(() => ({}));
    const f = fixture({
      owned: defineUnit({ id: "owned", imports: {}, exports: {}, setup }),
    });
    const original = plan("original", unit("original-unit", "owned", []));
    const admission = Promise.withResolvers<PlanAdmission>();
    vi.mocked(f.control.admitPlan).mockImplementationOnce(
      () => admission.promise,
    );
    const preparing = f.runtime.prepare(original).catch((error) => error);
    const closing = f.runtime.close();
    let settled = false;
    void closing.then(() => {
      settled = true;
    });
    await Promise.resolve();
    expect(settled).toBe(false);
    expect(setup).not.toHaveBeenCalled();
    expect(f.proofs.size).toBe(0);
    admission.resolve({
      authority,
      realm,
      execution: original.execution,
      decision: "admitted",
    });
    await preparing;
    expect(
      (await closing).every((outcome) => outcome.status === "released"),
    ).toBe(true);
    expect(setup).not.toHaveBeenCalled();
    expect(f.proofs.size).toBe(1);
  });

  it.each(["notAdmitted", "cleanupRequired"] as const)(
    "reconciles an unknown admission as %s without starting setup",
    async (decision) => {
      const setup = vi.fn(() => ({}));
      const f = fixture(
        { owned: defineUnit({ id: "owned", imports: {}, exports: {}, setup }) },
        1,
      );
      const original = plan("original", unit("original-unit", "owned", []));
      vi.mocked(f.control.admitPlan).mockRejectedValueOnce(
        new FrameError("outcome_unknown", "admission acknowledgement lost"),
      );
      await expect(f.runtime.prepare(original)).rejects.toMatchObject({
        code: "outcome_unknown",
      });
      await expect(
        f.runtime.prepare(plan("other", unit("other-unit", "owned", []))),
      ).rejects.toMatchObject({ code: "capacity" });
      expect(f.runtime.pendingProofs).toEqual([]);
      vi.mocked(f.control.admitPlan).mockResolvedValueOnce({
        authority,
        realm,
        execution: original.execution,
        decision,
      });
      expect(
        (await f.runtime.close()).every(
          (outcome) => outcome.status === "released",
        ),
      ).toBe(true);
      expect(f.proofs.size).toBe(decision === "cleanupRequired" ? 1 : 0);
      expect(setup).not.toHaveBeenCalled();
      expect(
        vi.mocked(f.control.admitPlan).mock.calls.map(([input]) => [input]),
      ).toEqual([[original], [original]]);
    },
  );

  it("retains an unknown admission after an ordinary refusal and retries original cleanup", async () => {
    const setup = vi.fn(() => ({}));
    const f = fixture({
      owned: defineUnit({ id: "owned", imports: {}, exports: {}, setup }),
    });
    const original = plan("original", unit("original-unit", "owned", []));
    vi.mocked(f.control.admitPlan).mockRejectedValue(
      new FrameError(
        "permission_denied",
        "old credential cannot observe original admission",
      ),
    );
    await expect(f.runtime.prepare(original)).rejects.toMatchObject({
      code: "permission_denied",
    });
    expect((await f.runtime.close())[0]!.status).toBe("unconfirmed");
    expect(f.proofs.size).toBe(0);
    vi.mocked(f.control.admitPlan).mockResolvedValue({
      authority,
      realm,
      execution: original.execution,
      decision: "cleanupRequired",
    });
    expect((await f.runtime.close())[0]!.status).toBe("released");
    expect(setup).not.toHaveBeenCalled();
    expect(f.proofs.size).toBe(1);
  });

  it("replaces a closed Runtime's cleanup channel without reopening admission", async () => {
    const setup = vi.fn(() => ({}));
    const f = fixture({
      owned: defineUnit({ id: "owned", imports: {}, exports: {}, setup }),
    });
    const original = plan("original", unit("original-unit", "owned", []));
    vi.mocked(f.control.admitPlan).mockRejectedValue(
      new FrameError("outcome_unknown", "original host unavailable"),
    );
    await expect(f.runtime.prepare(original)).rejects.toMatchObject({
      code: "outcome_unknown",
    });
    expect((await f.runtime.close())[0]!.status).toBe("unconfirmed");
    const current = { ...authority, epoch: "next-host" };
    const cleanup: HostControl = {
      ...f.control,
      reconnect: async () => ({
        authority: current,
        realm,
        mode: "cleanupOnly",
        executions: [],
      }),
      admitPlan: async (plan) => ({
        authority: current,
        realm,
        execution: plan.execution,
        decision: "cleanupRequired",
      }),
      prove: vi.fn(async (proof) => ({
        authority: current,
        closeId: proof.closeId,
        recorded: true,
      })),
    };
    await f.runtime.reconnect(cleanup);
    expect(f.runtime.connection).toBe("closed");
    expect((await f.runtime.close())[0]!.status).toBe("released");
    expect(vi.mocked(cleanup.prove).mock.calls[0]![0].authority).toEqual(
      authority,
    );
    expect(setup).not.toHaveBeenCalled();
    await expect(
      f.runtime.prepare(plan("new", unit("new-unit", "owned", []))),
    ).rejects.toMatchObject({ code: "unavailable" });
  });

  it("retains one exit owner when approved preparation exceeds the local child budget", async () => {
    const reader = defineUnit({
      id: "reader",
      imports: {},
      exports: {},
      setup({ lifetime }) {
        for (let index = 0; index < 257; index++)
          lifetime.branch(String(index));
        return {};
      },
    });
    const f = fixture({ reader });
    const overflow = plan("large", unit("source", "reader", []));
    await expect(f.runtime.prepare(overflow)).rejects.toMatchObject({
      code: "capacity",
    });
    const reload = vi.fn();
    await f.runtime.reload(reload);
    expect(reload).toHaveBeenCalledOnce();
    expect(f.proofs.size).toBe(1);
    expect([...f.proofs.values()][0]!.instances).toEqual([
      overflow.execution.id,
    ]);
  });
  it("keeps two plans and two same-contract slots exact without per-call RPC", async () => {
    const f = fixture({ reader, viewer });
    const a = await preparePreview(f.runtime, "a");
    const b = await preparePreview(f.runtime, "b");
    const aRef = a.objects.find((entry) => entry.export.name === "preview")!;
    const bRef = b.objects.find((entry) => entry.export.name === "preview")!;
    const aUse = await f.runtime.accept(f.grant("a", [aRef]));
    const bUse = await f.runtime.accept(f.grant("b", [bRef]));
    f.runtime.fence("a", "2");
    for (let i = 0; i < 20; i++)
      expect(await aUse.with(aRef, preview, (value) => value.text())).toBe(
        "a:source:a:destination",
      );
    expect(f.control.validateUse).toHaveBeenCalledTimes(2);
    expect(f.control.acquire).not.toHaveBeenCalled();
    await aUse.close();
    f.runtime.fence("a", "1");
    expect((await a.close()).status).toBe("released");
    expect(await bUse.with(bRef, preview, (value) => value.text())).toBe(
      "b:source:b:destination",
    );
    await f.runtime.close();
  });

  it("borrows identically named exports with the same object ID from their original executions", async () => {
    const f = fixture({ reader });
    const repeated = "00000000-0000-4000-8000-000000000001";
    const reference = async (id: string) => {
      const uuid = vi.spyOn(crypto, "randomUUID").mockReturnValueOnce(repeated);
      try {
        const live = await f.runtime.prepare(
          plan(
            id,
            unit(id, "reader", [{ name: "files", contract: files.ref }]),
          ),
        );
        return live.objects[0]!;
      } finally {
        uuid.mockRestore();
      }
    };
    try {
      const first = await reference("first");
      const second = await reference("second");
      expect([first.objectId, second.objectId]).toEqual([repeated, repeated]);
      const use = await f.runtime.accept(f.grant("first", [first, second]));
      for (const object of [first, second]) {
        expect(await use.with(object, files, (value) => value.read())).toBe(
          object.export.instanceId,
        );
      }
      await use.close();
    } finally {
      await f.runtime.close();
    }
  });

  it("rejects fake grants, wrong realms, relabeling and dependency cycles before invoking setup", async () => {
    const f = fixture({ reader, viewer });
    const first = previewPlan("a");
    const live = await preparePreview(f.runtime, "a");
    await expect(
      f.runtime.prepare({ ...first, scopeGeneration: "2" }),
    ).rejects.toThrow("relabeled");
    await expect(
      f.runtime.prepare({
        ...previewPlan("b"),
        realm: { ...realm, id: "another-window" },
      }),
    ).rejects.toThrow("another authority or realm");
    const grant = f.grant("a", [live.objects[0]!]);
    await expect(
      f.runtime.accept({ ...grant, approvalToken: "forged" }),
    ).rejects.toThrow("invalid use");
    const recursive = unit(
      "cycle",
      "reader",
      [{ name: "files", contract: files.ref }],
      [
        {
          slot: "self",
          contract: files.ref,
          kind: "local",
          local: { instanceId: "cycle", name: "files", contract: files.ref },
        },
      ],
    );
    await expect(f.runtime.prepare(plan("cycle", recursive))).rejects.toThrow(
      "dependency cycle",
    );
    await f.runtime.close();
  });

  it("keeps the original provider when admission yields across instance replacement", async () => {
    const setup = vi.fn(() => ({}));
    const consumer = defineUnit({
      id: "consumer",
      imports: { source: files },
      exports: {},
      setup,
    });
    const f = fixture({ reader, consumer });
    const source = unit("source", "reader", [
      { name: "files", contract: files.ref },
    ]);
    const original = await f.runtime.prepare(plan("original", source));
    const admission = Promise.withResolvers<PlanAdmission>();
    vi.mocked(f.control.admitPlan).mockReturnValueOnce(admission.promise);
    const approved = plan(
      "waiting",
      unit(
        "sink",
        "consumer",
        [],
        [
          {
            slot: "source",
            kind: "local",
            contract: files.ref,
            local: {
              instanceId: original.identity.id,
              name: "files",
              contract: files.ref,
            },
          },
        ],
      ),
    );
    const preparing = f.runtime.prepare(approved);
    expect((await original.close()).status).toBe("released");
    const replacement = await f.runtime.prepare(plan("replacement", source));
    admission.resolve({
      authority,
      realm,
      execution: approved.execution,
      decision: "admitted",
    });
    await expect(preparing).rejects.toMatchObject({ code: "stale_binding" });
    expect(setup).not.toHaveBeenCalled();
    expect((await replacement.close()).status).toBe("released");
    await f.runtime.close();
  });

  it("accepts an exact Host Use after ready committed but its ACK was lost", async () => {
    const f = fixture({ reader });
    vi.mocked(f.control.ready)
      .mockImplementationOnce(async (report) => {
        f.ready.set(report.execution.id, report);
        throw new Error("ACK lost");
      })
      .mockRejectedValueOnce(new FrameError("capacity", "recovery capacity"));
    await expect(
      f.runtime.prepare(
        plan(
          "a",
          unit("source", "reader", [{ name: "files", contract: files.ref }]),
        ),
      ),
    ).rejects.toMatchObject({ code: "outcome_unknown" });
    const reference = f.ready.get("a")!.objects[0]!.object;
    const use = await f.runtime.accept(f.grant("a", [reference]));
    expect(await use.with(reference, files, (value) => value.read())).toBe(
      "source",
    );
    const original = f.ready.get("a")!;
    await expect(
      f.runtime.prepare(
        plan(
          "a",
          unit("source", "reader", [{ name: "files", contract: files.ref }]),
        ),
      ),
    ).rejects.toMatchObject({ code: "outcome_unknown" });
    expect(await use.with(reference, files, (value) => value.read())).toBe(
      "source",
    );
    await f.runtime.prepare(
      plan(
        "a",
        unit("source", "reader", [{ name: "files", contract: files.ref }]),
      ),
    );
    expect(f.ready.get("a")).toEqual(original);
    expect(
      vi.mocked(f.control.ready).mock.calls.map(([input]) => [input]),
    ).toEqual([[original], [original], [original]]);
    await f.runtime.close();
  });

  it("retains an exact provider in another plan until its approved consumer exits", async () => {
    const released = vi.fn();
    const provider = defineUnit({
      id: "reader",
      imports: {},
      exports: { files },
      setup({ lifetime }) {
        lifetime.cleanup(released);
        return { files: { read: () => "shared" } };
      },
    });
    const consumer = defineUnit({
      id: "consumer",
      imports: { source: files },
      exports: { preview },
      setup({ imports }) {
        return { preview: { text: () => imports.source.read() } };
      },
    });
    const f = fixture({ reader: provider, consumer });
    const a = await f.runtime.prepare(
      plan(
        "provider",
        unit("source", "reader", [{ name: "files", contract: files.ref }]),
      ),
    );
    const b = await f.runtime.prepare(
      plan(
        "consumer",
        unit(
          "view",
          "consumer",
          [{ name: "preview", contract: preview.ref }],
          [
            {
              slot: "source",
              kind: "local",
              contract: files.ref,
              local: {
                instanceId: a.identity.id,
                name: "files",
                contract: files.ref,
              },
            },
          ],
        ),
      ),
    );
    const use = await f.runtime.accept(f.grant("consumer", b.objects));
    expect((await a.close()).status).toBe("unconfirmed");
    expect(released).not.toHaveBeenCalled();
    expect(
      await use.with(b.objects[0]!, preview, (value) => value.text()),
    ).toBe("shared");
    await b.close();
    expect((await a.wait()).status).toBe("released");
    expect(released).toHaveBeenCalledOnce();
    await f.runtime.close();
  });

  it("keeps a retired acquisition covered by its execution without materializing a late grant", async () => {
    const f = fixture({ reader });
    const live = await f.runtime.prepare(
      plan(
        "a",
        unit("source", "reader", [{ name: "files", contract: files.ref }]),
      ),
    );
    const grant = f.grant("a", live.objects, "late");
    let resolve!: (value: UseGrant) => void;
    vi.mocked(f.control.acquire).mockImplementation(
      () =>
        new Promise((yes) => {
          resolve = yes;
        }),
    );
    const admitted = f.runtime.acquire({
      operationId: "late",
      snapshotId: "snapshot",
      execution: live.identity,
      selections: [],
    });
    const rejected = expect(admitted).rejects.toMatchObject({
      code: "outcome_unknown",
    });
    f.runtime.disconnect();
    resolve(grant);
    await rejected;
    await f.runtime.close();
    expect([...f.proofs.values()]).toEqual([
      expect.objectContaining({
        scopeKind: "execution",
        status: "released",
        instances: [live.identity.id],
        scopeGeneration: "1",
      }),
    ]);
    expect(f.control.validateUse).not.toHaveBeenCalled();
  });

  it("retries an uncertain acquisition with its original operation and no second resource owner", async () => {
    const f = fixture({ reader });
    const live = await f.runtime.prepare(
      plan(
        "a",
        unit("source", "reader", [{ name: "files", contract: files.ref }]),
      ),
    );
    const grant = f.grant("a", live.objects, "one-admission");
    vi.mocked(f.control.acquire)
      .mockRejectedValueOnce(new Error("lost reply"))
      .mockRejectedValueOnce(new FrameError("capacity", "receipt capacity"))
      .mockRejectedValueOnce(
        new FrameError("unavailable", "receipt recovery unavailable"),
      )
      .mockResolvedValue(grant);
    const request = {
      operationId: "one-admission",
      snapshotId: "snapshot",
      execution: live.identity,
      selections: [],
    };
    await expect(f.runtime.acquire(request)).rejects.toThrow("lost reply");
    expect(f.runtime.hasPendingAcquisition(request.operationId)).toBe(true);
    await expect(
      f.runtime.acquire({ ...request, snapshotId: "changed" }),
    ).rejects.toMatchObject({ code: "invalid_plan" });
    for (const code of ["capacity", "unavailable"]) {
      await expect(f.runtime.acquire(request)).rejects.toMatchObject({ code });
      expect(f.runtime.hasPendingAcquisition(request.operationId)).toBe(true);
    }
    const use = await f.runtime.acquire(request);
    expect(f.runtime.hasPendingAcquisition(request.operationId)).toBe(false);
    expect(await f.runtime.acquire(request)).toBe(use);
    expect(await f.runtime.accept(grant)).toBe(use);
    expect(
      vi.mocked(f.control.acquire).mock.calls.map(([input]) => [input]),
    ).toEqual(Array.from({ length: 4 }, () => [request]));
    expect(f.control.validateUse).toHaveBeenCalledOnce();
    expect(
      await use.with(live.objects[0]!, files, (value) => value.read()),
    ).toBe("source");
    await f.runtime.reload(() => {});
    expect(
      [...f.proofs.values()].filter((proof) => proof.useId === grant.id),
    ).toHaveLength(1);
  });

  it.each(["acquire", "accept"] as const)(
    "retains an acknowledged acquisition through %s when current authority validation fails",
    async (entrance) => {
      const f = fixture({ reader });
      const live = await f.runtime.prepare(
        plan(
          "a",
          unit("source", "reader", [{ name: "files", contract: files.ref }]),
        ),
      );
      const grant = f.grant("a", live.objects, "accepted-admission");
      vi.mocked(f.control.acquire)
        .mockResolvedValueOnce(grant)
        .mockRejectedValue(
          new FrameError("unavailable", "receipt unavailable"),
        );
      vi.mocked(f.control.validateUse).mockRejectedValueOnce(
        new FrameError("capacity", "validation admission unavailable"),
      );
      const request = {
        operationId: grant.operationId,
        snapshotId: "snapshot",
        execution: live.identity,
        selections: [],
      };
      const accept = () =>
        entrance === "acquire"
          ? f.runtime.acquire(request)
          : f.runtime.accept(grant);
      await expect(accept()).rejects.toMatchObject({
        code: "capacity",
      });
      expect(f.runtime.hasPendingAcquisition(request.operationId)).toBe(true);
      const use = await accept();
      expect(await f.runtime.accept(grant)).toBe(use);
      expect(
        vi.mocked(f.control.acquire).mock.calls.map(([input]) => [input]),
      ).toEqual(entrance === "acquire" ? [[request]] : []);
      await f.runtime.close();
      expect(
        [...f.proofs.values()].filter((proof) => proof.useId === grant.id),
      ).toHaveLength(1);
    },
  );

  it.each(["acquire", "accept"] as const)(
    "joins delegated child work before the parent proof through %s",
    async (entrance) => {
      const f = fixture({ reader });
      const live = await f.runtime.prepare(
        plan(
          "a",
          unit("source", "reader", [{ name: "files", contract: files.ref }]),
        ),
      );
      const parentGrant = f.grant("a", live.objects, "parent");
      const parent = await f.runtime.accept(parentGrant);
      const childGrant = f.grant("a", live.objects, "child", parent.id);
      vi.mocked(f.control.acquire).mockResolvedValue(childGrant);
      const child = await (entrance === "accept"
        ? f.runtime.accept(childGrant)
        : f.runtime.acquire({
            operationId: childGrant.operationId,
            parentUseId: parent.id,
            execution: live.identity,
            snapshotId: "snapshot",
            selections: [],
          }));
      let release!: () => void;
      const work = child.with(live.objects[0]!, files, async (value) => {
        await new Promise<void>((resolve) => {
          release = resolve;
        });
        return value.read();
      });
      const closed = parent.close();
      const settled = vi.fn();
      void closed.then(settled);
      await Promise.resolve();
      expect(settled).not.toHaveBeenCalled();
      expect(child.lifetime.closing).toBe(true);
      expect(
        f.runtime.pendingProofs.some((proof) => proof.useId === parent.id),
      ).toBe(false);
      release();
      await work;
      expect((await closed).status).toBe("released");
      expect(() =>
        child.with(live.objects[0]!, files, (value) => value.read()),
      ).toThrow();
      await f.runtime.flushProofs();
      expect(
        [...f.proofs.values()].filter((proof) => proof.useId === parent.id),
      ).toHaveLength(1);
      expect(
        [...f.proofs.values()].filter((proof) => proof.useId === child.id),
      ).toHaveLength(1);
      await f.runtime.close();
    },
  );

  it("keeps an uncertain child reservation under its original parent", async () => {
    const f = fixture({ reader });
    const live = await f.runtime.prepare(
      plan(
        "a",
        unit("source", "reader", [{ name: "files", contract: files.ref }]),
      ),
    );
    const parent = await f.runtime.accept(f.grant("a", live.objects, "parent"));
    const request = {
      operationId: "unknown-child",
      parentUseId: parent.id,
      execution: live.identity,
      snapshotId: "snapshot",
      selections: [],
    };
    vi.mocked(f.control.acquire).mockRejectedValue(
      new FrameError("outcome_unknown", "lost acknowledgement"),
    );
    await expect(f.runtime.acquire(request)).rejects.toMatchObject({
      code: "outcome_unknown",
    });
    expect(f.runtime.hasPendingAcquisition(request.operationId)).toBe(true);
    expect((await parent.close()).status).toBe("released");
    expect(f.runtime.hasPendingAcquisition(request.operationId)).toBe(false);
    await expect(f.runtime.acquire(request)).rejects.toMatchObject({
      code: "closed",
    });
    expect(f.control.acquire).toHaveBeenCalledOnce();
    await f.runtime.close();
  });

  it.each(["acquire", "accept"] as const)(
    "closing a parent ends its delegated %s observation without waiting for the reply",
    async (entrance) => {
      const f = fixture({ reader });
      const live = await f.runtime.prepare(
        plan(
          "a",
          unit("source", "reader", [{ name: "files", contract: files.ref }]),
        ),
      );
      const parent = await f.runtime.accept(
        f.grant("a", live.objects, "parent"),
      );
      const child = f.grant("a", live.objects, "child", parent.id);
      const dispatch = Promise.withResolvers<AbortSignal | undefined>();
      const reply = Promise.withResolvers<void>();
      async function hold(signal?: AbortSignal): Promise<void> {
        dispatch.resolve(signal);
        await reply.promise;
      }
      vi.mocked(f.control.acquire).mockImplementationOnce(async (_, signal) => {
        await hold(signal);
        return child;
      });
      vi.mocked(f.control.validateUse).mockImplementationOnce((_, signal) =>
        hold(signal),
      );
      const result =
        entrance === "accept"
          ? f.runtime.accept(child)
          : f.runtime.acquire({
              operationId: child.operationId,
              parentUseId: parent.id,
              execution: live.identity,
              snapshotId: "snapshot",
              selections: [],
            });
      const outcome = result.then(
        () => "admitted",
        (error: FrameError) => error.code,
      );
      const signal = await dispatch.promise;
      const closing = parent.close();
      try {
        expect(signal?.aborted).toBe(true);
        expect(await outcome).toBe("closed");
        expect((await closing).status).toBe("released");
        expect(f.runtime.connection).toBe("connected");
        expect(f.runtime.hasPendingAcquisition(child.operationId)).toBe(false);
        await f.runtime.flushProofs();
        expect([...f.proofs.values()]).toEqual([
          expect.objectContaining({ scopeKind: "use", useId: parent.id }),
        ]);
      } finally {
        reply.resolve();
        await closing;
        await f.runtime.close();
      }
    },
  );

  it("leaves an HTTP/1.1 connection for preparation and RPCs when eight grants share a two-socket origin", async () => {
    const f = fixture({ reader });
    const live = await f.runtime.prepare(
      plan(
        "shared",
        unit("source", "reader", [{ name: "files", contract: files.ref }]),
      ),
    );
    const pool = new Agent({ keepAlive: true, maxSockets: 2 });
    const first = Promise.withResolvers<void>();
    const prepared = Promise.withResolvers<void>();
    let active = 0,
      peak = 0;
    const server = createServer((req, res) => {
      if (req.url === "/prepare") {
        prepared.resolve();
        res.end("ready");
        return;
      }
      if (req.url === "/other") {
        res.end("independent");
        return;
      }
      const id = req.url!.slice(1);
      peak = Math.max(peak, ++active);
      first.resolve();
      void prepared.promise.then(() => {
        --active;
        res.end(JSON.stringify(f.grant("shared", live.objects, id)));
      });
    });
    server.listen(0, "127.0.0.1");
    await once(server, "listening");
    const addr = server.address();
    if (!addr || typeof addr === "string")
      throw Error("HTTP listener has no port");
    const read = (path: string, signal?: AbortSignal) =>
      new Promise<string>((resolve, reject) => {
        const deadline = AbortSignal.timeout(3000);
        const request = get(
          {
            host: "127.0.0.1",
            port: addr.port,
            path,
            agent: pool,
            signal: signal ? AbortSignal.any([signal, deadline]) : deadline,
          },
          (response) => {
            let body = "";
            response.setEncoding("utf8").on("data", (chunk: string) => {
              body += chunk;
            });
            response.on("error", reject).on("end", () => resolve(body));
          },
        );
        request.on("error", reject);
      });
    const requestGrant = async (
      id: string,
      signal?: AbortSignal,
    ): Promise<UseGrant> => JSON.parse(await read("/" + id, signal));
    vi.mocked(f.control.acquire).mockImplementation((input, signal) =>
      requestGrant(input.operationId, signal),
    );
    const uses = Promise.all(
      Array.from({ length: 8 }, (_, index) =>
        index % 2 === 0
          ? f.runtime.acquireFrom((signal) =>
              requestGrant("product-" + index, signal),
            )
          : f.runtime.acquire({
              operationId: "portable-" + index,
              snapshotId: "snapshot",
              execution: live.identity,
              selections: [],
            }),
      ),
    );
    try {
      await first.promise;
      expect(await read("/other")).toBe("independent");
      expect(await read("/prepare")).toBe("ready");
      const admitted = await uses;
      expect(new Set(admitted.map((use) => use.id)).size).toBe(8);
      expect(peak).toBe(1);
      await Promise.all(admitted.map((use) => use.close()));
    } finally {
      prepared.resolve();
      await Promise.allSettled([uses]);
      pool.destroy();
      const stopped = once(server, "close");
      server.close();
      server.closeAllConnections();
      await stopped;
      await f.runtime.close();
    }
  });

  it("shares an in-flight owner across acquire and accept", async () => {
    const f = fixture({ reader });
    const live = await f.runtime.prepare(
      plan(
        "a",
        unit("source", "reader", [{ name: "files", contract: files.ref }]),
      ),
    );
    const grant = f.grant("a", live.objects, "original");
    let receive!: (value: UseGrant) => void;
    vi.mocked(f.control.acquire).mockImplementation(
      () =>
        new Promise((resolve) => {
          receive = resolve;
        }),
    );
    const acquired = f.runtime.acquire({
      operationId: grant.operationId,
      execution: live.identity,
      snapshotId: "snapshot",
      selections: [],
    });
    const accepted = f.runtime.accept(grant);
    const relabeled = expect(
      f.runtime.accept({ ...grant, id: "foreign-use" }),
    ).rejects.toMatchObject({ code: "permission_denied" });
    receive(grant);
    const [first, second] = await Promise.all([acquired, accepted]);
    await relabeled;
    expect(first).toBe(second);
    expect(f.control.validateUse).toHaveBeenCalledOnce();
    await first.close();
    await f.runtime.close();
    expect(
      [...f.proofs.values()].filter((proof) => proof.useId === grant.id),
    ).toHaveLength(1);
  });

  it("observes one terminal Use before proof ACK and discards historical grants without retaining their slot", async () => {
    const f = fixture({ reader }, 2);
    const live = await f.runtime.prepare(
      plan(
        "a",
        unit("source", "reader", [{ name: "files", contract: files.ref }]),
      ),
    );
    const grant = f.grant("a", live.objects, "original");
    const request = {
      operationId: grant.operationId,
      execution: live.identity,
      snapshotId: "snapshot",
      selections: [],
    };
    vi.mocked(f.control.acquire).mockResolvedValue(grant);
    const original = await f.runtime.acquire(request);
    await original.close();
    vi.mocked(f.control.prove).mockRejectedValueOnce(
      new Error("lost proof acknowledgement"),
    );
    await expect(f.runtime.flushProofs()).rejects.toThrow(
      "lost proof acknowledgement",
    );
    expect(await f.runtime.acquire(request)).toBe(original);
    expect(await f.runtime.accept(grant)).toBe(original);
    expect(original.lifetime.closing).toBe(true);
    await f.runtime.flushProofs();
    await expect(f.runtime.acquire(request)).rejects.toMatchObject({
      code: "stale_binding",
    });
    await expect(f.runtime.accept(grant)).rejects.toMatchObject({
      code: "stale_binding",
    });
    const next = f.grant("a", live.objects);
    const use = await f.runtime.accept(next);
    expect(
      await use.with(live.objects[0]!, files, (value) => value.read()),
    ).toBe("source");
    expect(
      [...f.proofs.values()].filter((proof) => proof.useId === grant.id),
    ).toHaveLength(1);
    await f.runtime.close();
  });

  it("retires a Use as soon as its proof is acknowledged during a larger flush", async () => {
    const f = fixture({ reader });
    const live = await f.runtime.prepare(
      plan(
        "a",
        unit("source", "reader", [{ name: "files", contract: files.ref }]),
      ),
    );
    const firstGrant = f.grant("a", live.objects);
    const first = await f.runtime.accept(firstGrant);
    const other = await f.runtime.accept(f.grant("a", live.objects));
    await first.close();
    await other.close();
    const entered = Promise.withResolvers<void>();
    const resume = Promise.withResolvers<void>();
    const prove = vi.mocked(f.control.prove).getMockImplementation()!;
    vi.mocked(f.control.prove)
      .mockImplementationOnce(prove)
      .mockImplementationOnce(async (proof) => {
        entered.resolve();
        await resume.promise;
        return prove(proof);
      });
    const flushing = f.runtime.flushProofs();
    try {
      await entered.promise;
      await expect(f.runtime.accept(firstGrant)).rejects.toMatchObject({
        code: "stale_binding",
      });
    } finally {
      resume.resolve();
      await flushing;
      await f.runtime.close();
    }
  });

  it("validates an acquisition receipt before attaching a request to a directly accepted Use", async () => {
    const f = fixture({ reader });
    const live = await f.runtime.prepare(
      plan(
        "a",
        unit("source", "reader", [{ name: "files", contract: files.ref }]),
      ),
    );
    const grant = f.grant("a", live.objects, "original");
    const original = await f.runtime.accept(grant);
    const request = {
      operationId: grant.operationId,
      execution: live.identity,
      snapshotId: "snapshot",
      selections: [],
    };
    let identityReads = 0;
    vi.mocked(f.control.acquire)
      .mockRejectedValueOnce(
        new FrameError(
          "invalid_plan",
          "operation has a different original input",
        ),
      )
      .mockResolvedValueOnce({
        ...grant,
        get id() {
          return ++identityReads === 1 ? grant.id : "replacement";
        },
      });
    await expect(
      f.runtime.acquire({ ...request, snapshotId: "foreign" }),
    ).rejects.toMatchObject({ code: "invalid_plan" });
    expect(original.lifetime.closing).toBe(false);
    expect(await f.runtime.acquire(request)).toBe(original);
    expect(identityReads).toBe(1);
    await expect(
      f.runtime.acquire({ ...request, snapshotId: "foreign" }),
    ).rejects.toMatchObject({ code: "invalid_plan" });
    expect(f.control.acquire).toHaveBeenCalledTimes(2);
    await f.runtime.close();
  });

  it("captures one Ready decision before interpreting its acknowledgement", async () => {
    const f = fixture({ reader });
    let reads = 0;
    vi.mocked(f.control.ready).mockResolvedValueOnce({
      get decision() {
        return ++reads === 1 ? "accepted" : "rejected";
      },
    });
    const execution = await f.runtime.prepare(
      plan(
        "a",
        unit("source", "reader", [{ name: "files", contract: files.ref }]),
      ),
    );
    expect(execution.objects).toHaveLength(1);
    expect(f.runtime.pendingProofs).toEqual([]);
    expect(reads).toBe(1);
    await f.runtime.close();
  });

  it("retains the prepared execution after a malformed Ready acknowledgement", async () => {
    const setup = vi.fn(() => ({ files: { read: () => "original" } }));
    const f = fixture({
      owned: defineUnit({
        id: "owned",
        imports: {},
        exports: { files },
        setup,
      }),
    });
    const original = plan(
      "original",
      unit("original-unit", "owned", [{ name: "files", contract: files.ref }]),
    );
    vi.mocked(f.control.ready).mockResolvedValueOnce(null as never);
    await expect(f.runtime.prepare(original)).rejects.toMatchObject({
      code: "outcome_unknown",
    });
    expect(f.runtime.pendingProofs).toEqual([]);
    const execution = await f.runtime.prepare(original);
    expect(execution.objects).toHaveLength(1);
    expect(f.runtime.pendingProofs).toEqual([]);
    expect(setup).toHaveBeenCalledOnce();
    const reports = vi
      .mocked(f.control.ready)
      .mock.calls.map(([report]) => report);
    expect(reports[1]).toBe(reports[0]);
    await f.runtime.close();
  });

  it("releases prepared resources after a Ready envelope is definitively refused", async () => {
    const f = fixture({ reader });
    vi.mocked(f.control.ready).mockRejectedValue(
      new FrameError("capacity", "ready envelope exceeds capacity"),
    );
    await expect(
      f.runtime.prepare(
        plan(
          "a",
          unit("source", "reader", [{ name: "files", contract: files.ref }]),
        ),
      ),
    ).rejects.toMatchObject({ code: "capacity" });
    expect(f.runtime.pendingProofs).toMatchObject([
      { scopeKind: "execution", execution: { id: "a" }, status: "released" },
    ]);
    await f.runtime.close();
  });

  it("recovers a proof backlog larger than one transport message without aggregating evidence", async () => {
    const f = fixture({ reader });
    const live = await f.runtime.prepare(
      plan(
        "a",
        unit("source", "reader", [{ name: "files", contract: files.ref }]),
      ),
    );
    for (let index = 0; index < 12; index++) {
      const use = await f.runtime.accept(f.grant("a", live.objects));
      await use.close();
    }
    const maximumMessageBytes = 1024;
    expect(
      new TextEncoder().encode(JSON.stringify(f.runtime.pendingProofs))
        .byteLength,
    ).toBeGreaterThan(maximumMessageBytes);
    const lifetime = new Lifetime("recovery-control");
    const delivered: CloseProof[] = [];
    const control = new HTTPControl({
      endpoint: "https://host.example/control",
      credential: "original-realm",
      maximumMessageBytes,
      lifetime,
      fetch: async (_url, options) => {
        const envelope = JSON.parse(String(options!.body));
        if (envelope.method === "reconnect")
          return Response.json({
            authority,
            realm,
            mode: "revalidated",
            executions: [
              { execution: live.identity, scopeId: "a", scopeGeneration: "1" },
            ],
          });
        expect(envelope.method).toBe("prove");
        const proof = envelope.input as CloseProof;
        delivered.push(proof);
        return Response.json({
          authority,
          closeId: proof.closeId,
          recorded: true,
        });
      },
    });
    await f.runtime.reconnect(control);
    expect(delivered).toHaveLength(12);
    expect(f.runtime.pendingProofs).toHaveLength(0);
    await f.runtime.close();
    await lifetime.close();
  });

  it("routes native event payloads locally under one approved use", async () => {
    const event = new Event<{ object: object }>(
      ref("documents.changed", "event"),
    );
    const emitter = defineUnit({
      id: "events",
      imports: {},
      exports: { event },
      setup: () => ({ event: { object: {} } }),
    });
    const f = fixture({ events: emitter });
    const live = await f.runtime.prepare(
      plan(
        "a",
        unit("events", "events", [{ name: "event", contract: event.ref }]),
      ),
    );
    const grant = f.grant("a", live.objects);
    const listener = vi.fn();
    const route = await f.runtime.route(
      {
        id: "route",
        use: grant,
        source: live.objects[0]!.export,
        receiver: live.objects[0]!.export,
      },
      event,
      listener,
    );
    const payload = { object: {} };
    await route.dispatch(payload);
    await route.dispatch(payload);
    expect(listener.mock.calls[0]![0]).toBe(payload);
    expect(f.control.validateRoute).toHaveBeenCalledOnce();
    expect(f.control.validateUse).toHaveBeenCalledOnce();
    await route.close();
    await expect(route.dispatch(payload)).rejects.toMatchObject({
      code: "closed",
    });
    await f.runtime.close();
  });

  it("materializes the route grant that crossed its validation boundary", async () => {
    const event = new Event<void>(ref("documents.changed", "event"));
    const f = fixture({
      events: defineUnit({
        id: "events",
        imports: {},
        exports: { event },
        setup: () => ({ event: undefined }),
      }),
    });
    const live = await f.runtime.prepare(
      plan(
        "a",
        unit("events", "events", [{ name: "event", contract: event.ref }]),
      ),
    );
    const approved = f.grant("a", live.objects);
    const replacement = f.grant("a", live.objects);
    const received = {
      id: "route",
      use: approved,
      source: live.objects[0]!.export,
      receiver: live.objects[0]!.export,
    };
    const validation = Promise.withResolvers<void>();
    vi.mocked(f.control.validateRoute).mockReturnValueOnce(validation.promise);
    const pending = f.runtime.route(received, event, () => {});
    received.use = replacement;
    validation.resolve();
    const route = await pending;
    expect(f.control.validateUse).toHaveBeenCalledWith(
      approved,
      expect.any(AbortSignal),
    );
    await route.close();
    await f.runtime.close();
  });

  it("retains failed consumers and their providers while independent work exits", async () => {
    let proof!: Cleanup;
    const released: string[] = [];
    const provider = defineUnit({
      id: "provider",
      imports: {},
      exports: { files },
      setup({ lifetime }) {
        lifetime.cleanup(() => {
          released.push("provider");
        });
        return { files: { read: () => "owned" } };
      },
    });
    const consumer = defineUnit({
      id: "consumer",
      imports: { source: files },
      exports: { preview },
      setup({ imports, lifetime }) {
        proof = lifetime.cleanup(() => {
          throw new Error("not released");
        });
        return { preview: { text: () => imports.source.read() } };
      },
    });
    const independent = defineUnit({
      id: "independent",
      imports: {},
      exports: {},
      setup({ lifetime }) {
        lifetime.cleanup(() => {
          released.push("independent");
        });
        return {};
      },
    });
    const f = fixture({ provider, consumer, independent });
    const source = await f.runtime.prepare(
      plan(
        "source",
        unit("provider", "provider", [{ name: "files", contract: files.ref }]),
      ),
    );
    const dependent = await f.runtime.prepare(
      plan(
        "dependent",
        unit(
          "consumer",
          "consumer",
          [{ name: "preview", contract: preview.ref }],
          [
            {
              slot: "source",
              contract: files.ref,
              kind: "local",
              local: {
                instanceId: source.identity.id,
                name: "files",
                contract: files.ref,
              },
            },
          ],
        ),
      ),
    );
    const separate = await f.runtime.prepare(
      plan("separate", unit("independent", "independent", [])),
    );
    expect((await dependent.close()).status).toBe("unconfirmed");
    expect((await source.close()).status).toBe("unconfirmed");
    expect((await separate.close()).status).toBe("released");
    expect(released).toEqual(["independent"]);
    expect(f.runtime.pendingProofs.map((proof) => proof.execution.id)).toEqual([
      "separate",
    ]);
    proof.confirmReleased("original resource confirmed termination");
    expect((await dependent.wait()).status).toBe("released");
    expect((await source.wait()).status).toBe("released");
    expect(released).toEqual(["independent", "provider"]);
    await f.runtime.flushProofs();
    expect(f.proofs.size).toBe(3);
  });

  it("replays immutable proof after lost ACK without rerunning cleanup or reloading early", async () => {
    let cleanup = 0;
    const owned = defineUnit({
      id: "owned",
      imports: {},
      exports: {},
      setup({ lifetime }) {
        lifetime.cleanup(() => {
          cleanup++;
        });
        return {};
      },
    });
    const f = fixture({ owned });
    await f.runtime.prepare(plan("a", unit("owned", "owned", [])));
    const original = f.control.prove;
    vi.mocked(f.control.prove).mockImplementationOnce(async (proof) => {
      await original(proof);
      throw new Error("ack lost");
    });
    const reload = vi.fn();
    await expect(f.runtime.reload(reload)).rejects.toThrow("ack lost");
    expect(reload).not.toHaveBeenCalled();
    expect(cleanup).toBe(1);
    const proof = f.runtime.pendingProofs[0]!;
    await f.runtime.reload(reload);
    expect(reload).toHaveBeenCalledOnce();
    expect(cleanup).toBe(1);
    expect(f.proofs.get(proof.closeId)).toEqual(proof);
  });

  it("joins the original proof delivery when its control adapter reenters flushing", async () => {
    const f = fixture({ reader });
    const execution = await f.runtime.prepare(
      plan(
        "original",
        unit("reader", "reader", [{ name: "files", contract: files.ref }]),
      ),
    );
    await execution.close();
    const prove = vi.mocked(f.control.prove).getMockImplementation()!;
    let reentered: Promise<void> | undefined;
    vi.mocked(f.control.prove).mockImplementationOnce((proof) => {
      reentered = f.runtime.flushProofs();
      return prove(proof);
    });

    await f.runtime.flushProofs();
    await reentered;
    expect(f.control.prove).toHaveBeenCalledOnce();
    expect(f.runtime.pendingProofs).toEqual([]);
    await f.runtime.close();
  });

  it("invalidates concurrent old polls when a manual execution settles during their observation", async () => {
    const f = fixture({ reader }, 1);
    const original = plan(
      "original",
      unit("original-reader", "reader", [
        { name: "files", contract: files.ref },
      ]),
    );
    const firstReply = Promise.withResolvers<Poll>();
    const secondReply = Promise.withResolvers<Poll>();
    vi.mocked(f.control.poll)
      .mockReturnValueOnce(firstReply.promise)
      .mockReturnValueOnce(secondReply.promise);
    const firstSchedule = vi.fn<(plans: readonly LocalPlan[]) => void>();
    const secondSchedule = vi.fn<(plans: readonly LocalPlan[]) => void>();
    const firstPoll = f.runtime.poll(firstSchedule);
    const secondPoll = f.runtime.poll(secondSchedule);

    const execution = await f.runtime.prepare(original);
    await execution.close();
    await f.runtime.flushProofs();
    const next = await f.runtime.prepare(
      plan(
        "next",
        unit("next-reader", "reader", [{ name: "files", contract: files.ref }]),
      ),
    );
    const oldReply: Poll = {
      authority,
      realm,
      plans: [original],
      fences: [],
    };
    firstReply.resolve(oldReply);
    await firstPoll;
    expect(firstSchedule).toHaveBeenCalledExactlyOnceWith([]);
    await next.close();
    await f.runtime.flushProofs();

    const fresh = plan(
      "fresh",
      unit("fresh-reader", "reader", [{ name: "files", contract: files.ref }]),
    );
    vi.mocked(f.control.poll).mockResolvedValueOnce({
      ...oldReply,
      plans: [fresh],
    });
    const freshSchedule = vi.fn<(plans: readonly LocalPlan[]) => void>();
    await f.runtime.poll(freshSchedule);
    expect(freshSchedule).toHaveBeenCalledExactlyOnceWith([fresh]);

    secondReply.resolve(oldReply);
    await secondPoll;
    expect(secondSchedule).toHaveBeenCalledExactlyOnceWith([]);
    expect(f.control.admitPlan).toHaveBeenCalledTimes(2);
    expect(f.runtime.pendingProofs).toEqual([]);
    await f.runtime.close();
  });

  it.each(["notAdmitted", "settled"] as const)(
    "invalidates an old poll when its original admission is %s",
    async (decision) => {
      const setup = vi.fn(() => ({}));
      const f = fixture(
        { owned: defineUnit({ id: "owned", imports: {}, exports: {}, setup }) },
        1,
      );
      const original = plan("original", unit("original-unit", "owned", []));
      const reply = Promise.withResolvers<Poll>();
      vi.mocked(f.control.poll).mockReturnValueOnce(reply.promise);
      const schedule = vi.fn<(plans: readonly LocalPlan[]) => void>();
      const polling = f.runtime.poll(schedule);
      vi.mocked(f.control.admitPlan).mockResolvedValueOnce({
        authority,
        realm,
        execution: original.execution,
        decision,
      });
      await expect(f.runtime.prepare(original)).rejects.toMatchObject({
        code: "stale_binding",
      });
      expect(setup).not.toHaveBeenCalled();
      const next = await f.runtime.prepare(
        plan("next", unit("next-unit", "owned", [])),
      );
      reply.resolve({
        authority,
        realm,
        plans: [original],
        fences: [],
      });
      await polling;
      expect(schedule).toHaveBeenCalledExactlyOnceWith([]);
      expect(f.control.admitPlan).toHaveBeenCalledTimes(2);
      expect(f.control.prove).not.toHaveBeenCalled();
      await next.close();
      await f.runtime.close();
    },
  );

  it("still applies fences when an acknowledgement invalidates older pending plans", async () => {
    const f = fixture({ reader }, 2);
    const releasedPlan = plan(
      "released",
      unit("released-reader", "reader", [
        { name: "files", contract: files.ref },
      ]),
    );
    const activePlan = plan(
      "active",
      unit("active-reader", "reader", [{ name: "files", contract: files.ref }]),
    );
    const released = await f.runtime.prepare(releasedPlan);
    const active = await f.runtime.prepare(activePlan);
    const reply = Promise.withResolvers<Poll>();
    vi.mocked(f.control.poll).mockReturnValueOnce(reply.promise);
    const schedule = vi.fn<(plans: readonly LocalPlan[]) => void>();
    const polling = f.runtime.poll(schedule);
    await released.close();
    await f.runtime.flushProofs();
    reply.resolve({
      authority,
      realm,
      plans: [releasedPlan],
      fences: [
        {
          scopeId: activePlan.scopeId,
          scopeGeneration: activePlan.scopeGeneration,
        },
      ],
    });
    await polling;
    expect(schedule).toHaveBeenCalledExactlyOnceWith([]);
    expect((await active.wait()).status).toBe("released");
    expect(f.runtime.pendingProofs.map((proof) => proof.execution.id)).toEqual([
      "active",
    ]);
    await f.runtime.close();
  });

  it("revalidates only live executions after a released execution loses its proof acknowledgement", async () => {
    const f = fixture({ reader });
    const released = await f.runtime.prepare(
      plan(
        "released",
        unit("released-reader", "reader", [
          { name: "files", contract: files.ref },
        ]),
      ),
    );
    const active = await f.runtime.prepare(
      plan(
        "active",
        unit("active-reader", "reader", [
          { name: "files", contract: files.ref },
        ]),
      ),
    );
    await released.close();
    const prove = vi.mocked(f.control.prove).getMockImplementation()!;
    vi.mocked(f.control.prove).mockImplementationOnce(async (proof) => {
      await prove(proof);
      throw new FrameError("outcome_unknown", "proof acknowledgement was lost");
    });
    await expect(f.runtime.flushProofs()).rejects.toMatchObject({
      code: "outcome_unknown",
    });
    const originalProof = f.runtime.pendingProofs[0]!;
    f.runtime.disconnect();
    await f.runtime.reconnect(f.control);
    expect(f.control.reconnect).toHaveBeenCalledExactlyOnceWith(
      {
        authority,
        realm,
        executions: [active.identity],
      },
      expect.any(AbortSignal),
    );
    expect(f.runtime.connection).toBe("connected");
    expect(f.runtime.pendingProofs).toEqual([]);
    expect(f.proofs.get(originalProof.closeId)).toEqual(originalProof);
    expect(active.objects).toHaveLength(1);
    await f.runtime.close();
  });

  it("confirms execution exit with the original proof while a publication reply is outstanding", async () => {
    const contributor = defineUnit({
      id: "contributor",
      imports: {},
      exports: { additions },
      setup: () => ({
        additions: contribution({ title: "base" }, { value: "base" }),
      }),
    });
    const f = fixture({ contributor });
    const execution = await f.runtime.prepare(
      plan(
        "a",
        unit("contributor", "contributor", [
          { name: "additions", contract: additions.ref },
        ]),
      ),
    );
    const dispatch = Promise.withResolvers<AbortSignal | undefined>();
    const reply = Promise.withResolvers<void>();
    vi.mocked(f.control.publish).mockImplementationOnce(
      async (request, signal) => {
        dispatch.resolve(signal);
        await reply.promise;
        return {
          decision: "accepted",
          publication: {
            id: "published",
            operationId: request.operationId,
            revision: "1",
            object: request.object,
          },
        };
      },
    );
    const publishing = f.runtime.publish(
      execution.identity,
      additions,
      "dynamic",
      { title: "Original" },
      { value: "dynamic object" },
    );
    const signal = await dispatch.promise;
    const closing = execution.close();
    try {
      expect(signal?.aborted).toBe(true);
      const publication = await publishing;
      expect(publication.outcome.decision).toBe("unknown");
      expect((await closing).status).toBe("released");
      await f.runtime.flushProofs();
      expect([...f.proofs.values()]).toEqual([
        expect.objectContaining({
          scopeKind: "execution",
          execution: execution.identity,
        }),
      ]);
      reply.resolve();
      await Promise.resolve();
      expect((await publication.observe()).decision).toBe("unknown");
    } finally {
      reply.resolve();
      await publishing;
      await closing;
      await f.runtime.close();
    }
  });

  it("keeps a dynamic native object after publication ACK loss and rejects disconnected admission", async () => {
    const contributor = defineUnit({
      id: "contributor",
      imports: {},
      exports: { additions },
      setup() {
        const value = { value: "base" };
        return { additions: contribution({ title: "base" }, value) };
      },
    });
    const f = fixture({ contributor });
    await f.runtime.prepare(
      plan(
        "a",
        unit("contributor", "contributor", [
          { name: "additions", contract: additions.ref },
        ]),
      ),
    );
    vi.mocked(f.control.publish).mockImplementationOnce(
      async (request: PublicationRequest) => {
        f.publications.set(request.operationId, {
          decision: "accepted",
          publication: {
            id: "published",
            operationId: request.operationId,
            revision: "2",
            object: request.object,
          },
        });
        throw new Error("ACK lost");
      },
    );
    const publication = await f.runtime.publish(
      { id: "a", generation: "1" },
      additions,
      "dynamic",
      { title: "Original" },
      { value: "native object" },
    );
    expect(publication.outcome.decision).toBe("unknown");
    const use = await f.runtime.accept(f.grant("a", [publication.object]));
    expect(
      await use.with(publication.object, additions, (value) => value.value),
    ).toBe("native object");
    f.runtime.disconnect();
    await expect(
      f.runtime.accept(f.grant("a", [publication.object])),
    ).rejects.toThrow("no new framework work");
    await f.runtime.reconnect(f.control);
    expect((await publication.observe()).decision).toBe("accepted");
    expect((await publication.withdraw()).decision).toBe("accepted");
    expect(
      f.runtime.pendingProofs.some(
        (proof) => proof.scopeKind === "publication",
      ),
    ).toBe(false);
    expect(
      await use.with(publication.object, additions, (value) => value.value),
    ).toBe("native object");
    await use.close();
    await vi.waitFor(() =>
      expect(
        f.runtime.pendingProofs.some(
          (proof) => proof.publicationId === "published",
        ),
      ).toBe(true),
    );
    expect(
      f.runtime.pendingProofs.find(
        (proof) => proof.publicationId === "published",
      )?.instances,
    ).toEqual(["a"]);
    const successor = await f.runtime.publish(
      { id: "a", generation: "1" },
      additions,
      "dynamic",
      { title: "Replacement" },
      { value: "new native object" },
    );
    const nextUse = await f.runtime.accept(f.grant("a", [successor.object]));
    expect(
      await nextUse.with(successor.object, additions, (value) => value.value),
    ).toBe("new native object");
    expect(() =>
      nextUse.with(publication.object, additions, (value) => value.value),
    ).toThrow("outside this use grant");
    await nextUse.close();
    await expect(
      f.runtime.accept(f.grant("a", [publication.object])),
    ).rejects.toMatchObject({ code: "stale_binding" });
    await expect(publication.withdraw()).rejects.toMatchObject({
      code: "closed",
    });
    await f.runtime.close();
  });

  it("stages setup contributions in ready without waiting for its own publication ACK", async () => {
    const contributor = defineUnit({
      id: "contributor",
      imports: {},
      exports: { additions },
      setup() {
        const metadata = { title: "before" };
        return { additions: contribution(metadata, { value: "kept" }) };
      },
    });
    const f = fixture({ contributor });
    await f.runtime.prepare(
      plan(
        "a",
        unit("contributor", "contributor", [
          { name: "additions", contract: additions.ref },
        ]),
      ),
    );
    expect(f.ready.get("a")!.objects[0]!.metadataJson).toBe(
      '{"title":"before"}',
    );
    expect(f.control.publish).not.toHaveBeenCalled();
    await f.runtime.close();
  });

  it("covers accepted dynamic objects with their execution exit without a separate withdrawal", async () => {
    const cleanup = vi.fn();
    const contributor = defineUnit({
      id: "contributor",
      imports: {},
      exports: { additions },
      setup(context) {
        context.lifetime.cleanup(cleanup);
        const value = { value: "base" };
        return { additions: contribution({ title: "base" }, value) };
      },
    });
    const f = fixture({ contributor });
    const live = await f.runtime.prepare(
      plan(
        "a",
        unit("contributor", "contributor", [
          { name: "additions", contract: additions.ref },
        ]),
      ),
    );
    const publication = await f.runtime.publish(
      live.identity,
      additions,
      "dynamic",
      { title: "Dynamic" },
      { value: "owned" },
    );
    expect(publication.outcome.decision).toBe("accepted");
    expect((await f.runtime.close())[0]!.status).toBe("released");
    expect(cleanup).toHaveBeenCalledOnce();
    expect(f.control.withdraw).not.toHaveBeenCalled();
    expect([...f.proofs.values()].map((proof) => proof.scopeKind)).toEqual([
      "execution",
    ]);
    expect(f.runtime.pendingProofs).toHaveLength(0);
    await f.runtime.reload(() => {});
    expect(cleanup).toHaveBeenCalledOnce();
  });

  it("keeps execution protection when dynamic objects exit before another cleanup is confirmed", async () => {
    let cleanup!: Cleanup;
    const contributor = defineUnit({
      id: "contributor",
      imports: {},
      exports: { additions },
      setup(context) {
        cleanup = context.lifetime.cleanup(() => ({ status: "unconfirmed" }));
        const value = { value: "base" };
        return { additions: contribution({ title: "base" }, value) };
      },
    });
    const f = fixture({ contributor });
    const live = await f.runtime.prepare(
      plan(
        "a",
        unit("contributor", "contributor", [
          { name: "additions", contract: additions.ref },
        ]),
      ),
    );
    const publication = await f.runtime.publish(
      live.identity,
      additions,
      "dynamic",
      { title: "Dynamic" },
      { value: "owned" },
    );
    expect(publication.outcome.decision).toBe("accepted");
    expect((await f.runtime.close())[0]!.status).toBe("unconfirmed");
    expect(f.control.prove).not.toHaveBeenCalled();
    expect(f.runtime.pendingProofs).toHaveLength(0);
    const reload = vi.fn();
    await expect(f.runtime.reload(reload)).rejects.toMatchObject({
      code: "close_unconfirmed",
    });
    expect(reload).not.toHaveBeenCalled();
    cleanup.confirmReleased("original resource termination confirmed");
    expect((await live.wait()).status).toBe("released");
    await f.runtime.reload(reload);
    expect(reload).toHaveBeenCalledOnce();
    expect([...f.proofs.values()].map((proof) => proof.scopeKind)).toEqual([
      "execution",
    ]);
  });

  it("retains terminal handles without retaining their Runtime or native object payloads", async () => {
    const collect = (globalThis as { gc?: () => void }).gc;
    if (!collect)
      throw new Error("this required retention test needs Node --expose-gc");
    const { retained, references } = await closedHandles();
    let remaining: string[] = [];
    for (let attempt = 0; attempt < 50; attempt++) {
      await new Promise((resolve) => setTimeout(resolve, 0));
      collect();
      await new Promise((resolve) => setTimeout(resolve, 0));
      remaining = references
        .filter((entry) => entry.reference.deref() !== undefined)
        .map((entry) => entry.name);
      if (!remaining.length) break;
    }
    expect(remaining).toEqual([]);
    expect(retained.execution.identity.id).toBe("retention");
    expect(retained.use.id).toBeTruthy();
    expect(retained.exit.outcome.status).toBe("released");
    expect(retained.publication.outcome.decision).toBe("accepted");
    await expect(retained.route.dispatch({ object: {} })).rejects.toMatchObject(
      {
        code: "closed",
      },
    );
  });
});

async function closedHandles() {
  const payload = { bytes: new Uint8Array(8 * 1024 * 1024) };
  const dynamic = { bytes: new Uint8Array(8 * 1024 * 1024) };
  const point = new Point<{ title: string }, typeof payload>(
    ref("documents.retention", "point"),
  );
  const event = new Event<{ object: object }>(
    ref("documents.retention.changed", "event"),
  );
  const definition = defineUnit({
    id: "retention",
    imports: {},
    exports: { payload: point, changes: event },
    setup() {
      return {
        payload: contribution({ title: "original" }, payload),
        changes: { object: payload },
      };
    },
  });
  const unavailable = async () => {
    throw new Error("unexpected retention fixture control operation");
  };
  // Instrumented mocks keep their implementations in Vitest's global registry.
  // This fixture uses ordinary functions so only the public handles retain state.
  const control: HostControl = {
    admitPlan: async (plan) => ({
      authority,
      realm,
      execution: plan.execution,
      decision: "admitted",
    }),
    ready: async () => ({ decision: "accepted" }),
    acquire: unavailable,
    validateUse: async () => {},
    validateRoute: async () => {},
    snapshot: unavailable,
    closeSnapshot: unavailable,
    publish: async (request) => ({
      decision: "accepted",
      publication: {
        id: "retained-publication",
        operationId: request.operationId,
        revision: "1",
        object: request.object,
      },
    }),
    publication: unavailable,
    withdraw: unavailable,
    prove: async (proof) => ({
      closeId: proof.closeId,
      authority,
      recorded: true,
    }),
    reconnect: unavailable,
    poll: unavailable,
  };
  const runtime = new Runtime({
    authority,
    realm,
    control,
    proofCapacity: 32,
    load: () => definition,
    remote: unavailable,
  });
  const execution = await runtime.prepare(
    plan(
      "retention",
      unit("retention", "retention", [
        { name: "payload", contract: point.ref },
        { name: "changes", contract: event.ref },
      ]),
    ),
  );
  const publication = await runtime.publish(
    execution.identity,
    point,
    "dynamic",
    { title: "dynamic" },
    dynamic,
  );
  const grant: UseGrant = {
    operationId: "retention-use",
    id: "retention-use",
    approvalToken: "approved-retention-use",
    authority,
    realm,
    execution: execution.identity,
    scopeId: "retention",
    scopeGeneration: "1",
    objects: execution.objects,
  };
  const use = await runtime.accept(grant);
  const eventObject = execution.objects.find(
    (object) => object.export.name === "changes",
  )!;
  const route = await runtime.route(
    {
      id: "retention-route",
      use: grant,
      source: eventObject.export,
      receiver: eventObject.export,
    },
    event,
    () => {},
  );
  const exit = use.lifetime.beginClose();
  await runtime.close();
  expect(runtime.pendingProofs).toHaveLength(0);
  return {
    retained: { execution, use, exit, publication, route },
    references: [
      { name: "Runtime", reference: new WeakRef(runtime) },
      { name: "static object", reference: new WeakRef(payload) },
      { name: "dynamic object", reference: new WeakRef(dynamic) },
    ],
  };
}

it.each(["disconnect", "reconnect", "fence"])(
  "rechecks authority after slow proxy creation on %s",
  async (mode) => {
    const service = new Service({ ...files.ref, mode: "portable" });
    const setup = vi.fn(() => ({}));
    const definition = defineUnit({
      id: "sink",
      imports: { value: service },
      exports: {},
      setup,
    });
    const f = fixture({});
    const entered = Promise.withResolvers<void>(),
      proceed = Promise.withResolvers<void>();
    const runtime = new Runtime({
      authority,
      realm,
      control: f.control,
      proofCapacity: 2,
      load: () => definition,
      remote: async () => {
        entered.resolve();
        await proceed.promise;
        return {};
      },
    });
    const item = unit(
      "u",
      "sink",
      [],
      [
        {
          slot: "value",
          kind: "remote",
          contract: service.ref,
          remote: {
            token: "approved",
            source: {
              installationId: "src",
              release: digest,
              unitId: "source",
              export: "service",
              contract: service.ref,
            },
          },
        },
      ],
    );
    const preparing = runtime.prepare(plan("scope", item));
    await entered.promise;
    if (mode === "fence") runtime.fence("scope", "1");
    else {
      runtime.disconnect();
      if (mode === "reconnect") await runtime.reconnect(f.control);
    }
    proceed.resolve();
    await expect(preparing).rejects.toThrow();
    expect(setup).not.toHaveBeenCalled();
    expect(f.control.ready).not.toHaveBeenCalled();
    await runtime.close();
  },
);

it("represents optional prototype-named slots as own absent properties", async () => {
  const names = ["__proto__", "constructor", "toString"];
  const f = fixture({
    sink: defineUnit({
      id: "sink",
      imports: Object.fromEntries(names.map((name) => [name, optional(files)])),
      exports: {},
      setup({ imports }) {
        for (const name of names) {
          expect(Object.hasOwn(imports, name)).toBe(true);
          expect(imports[name]).toBeUndefined();
        }
        return {};
      },
    }),
  });
  await f.runtime.prepare(
    plan(
      "scope",
      unit(
        "u",
        "sink",
        [],
        names.map((slot) => ({ slot, contract: files.ref, kind: "absent" })),
      ),
    ),
  );
  await f.runtime.close();
});

it("returns each confirmed refusal's reservation without closing the execution", async () => {
  const f = fixture({});
  const definition = defineUnit({
    id: "sink",
    imports: {},
    exports: { point: additions },
    setup: () => ({
      point: contribution({ title: "base" }, { value: "base" }),
    }),
  });
  const runtime = new Runtime({
    authority,
    realm,
    control: f.control,
    proofCapacity: 2,
    load: () => definition,
    remote: () => {
      throw new Error("unexpected remote import");
    },
  });
  const { identity } = await runtime.prepare(
    plan(
      "scope",
      unit("u", "sink", [{ name: "point", contract: additions.ref }]),
    ),
  );
  const refusal = new FrameError("capacity", "confirmed refusal");
  vi.mocked(f.control.acquire).mockRejectedValue(refusal);
  vi.mocked(f.control.publish).mockRejectedValue(refusal);
  for (let index = 0; index < 12; index++) {
    await expect(
      runtime.acquire({
        operationId: String(index),
        execution: identity,
        snapshotId: "expired",
        selections: [],
      }),
    ).rejects.toBe(refusal);
    expect(runtime.hasPendingAcquisition(String(index))).toBe(false);
    await expect(
      runtime.publish(
        identity,
        additions,
        "item",
        { title: "x" },
        { value: "x" },
      ),
    ).rejects.toBe(refusal);
  }
  vi.mocked(f.control.publish).mockResolvedValue({ decision: "rejected" });
  expect(
    (
      await runtime.publish(
        identity,
        additions,
        "item",
        { title: "x" },
        { value: "x" },
      )
    ).outcome.decision,
  ).toBe("rejected");
  vi.mocked(f.control.publish).mockResolvedValue({ decision: "accepted" });
  const unknown = await runtime.publish(
    identity,
    additions,
    "item",
    { title: "x" },
    { value: "x" },
  );
  expect(unknown.outcome).toMatchObject({
    decision: "unknown",
    problem: expect.any(String),
  });
  vi.mocked(f.control.publication).mockResolvedValue({ decision: "rejected" });
  expect((await unknown.observe()).decision).toBe("rejected");
  await runtime.close();
});

it.each([null, undefined])(
  "rejects a missing Point implementation at every staging entrance: %s",
  async (missing) => {
    const makeUnit = (value: { value: string }) =>
      defineUnit({
        id: "contributor",
        imports: {},
        exports: { additions },
        setup: () => ({ additions: contribution({ title: "base" }, value) }),
      });
    const approved = plan(
      "a",
      unit("contributor", "contributor", [
        { name: "additions", contract: additions.ref },
      ]),
    );
    const incomplete = fixture({
      contributor: makeUnit(missing as unknown as { value: string }),
    });
    await expect(incomplete.runtime.prepare(approved)).rejects.toMatchObject({
      code: "contract_mismatch",
    });
    expect(incomplete.control.ready).not.toHaveBeenCalled();
    await incomplete.runtime.close();

    const f = fixture({ contributor: makeUnit({ value: "base" }) }, 2);
    await f.runtime.prepare(approved);
    await expect(
      f.runtime.publish(
        approved.execution,
        additions,
        "dynamic",
        { title: "dynamic" },
        missing as unknown as { value: string },
      ),
    ).rejects.toMatchObject({ code: "contract_mismatch" });
    expect(f.control.publish).not.toHaveBeenCalled();
    const publication = await f.runtime.publish(
      approved.execution,
      additions,
      "dynamic",
      { title: "dynamic" },
      { value: "present" },
    );
    expect(publication.outcome.decision).toBe("accepted");
    await f.runtime.close();
  },
);

it("retains publication identity and retries the same withdrawal after refusal or uncertainty", async () => {
  const contributor = defineUnit({
    id: "contributor",
    imports: {},
    exports: { additions },
    setup: () => ({
      additions: contribution({ title: "base" }, { value: "base" }),
    }),
  });
  const f = fixture({ contributor });
  const approved = plan(
    "a",
    unit("contributor", "contributor", [
      { name: "additions", contract: additions.ref },
    ]),
  );
  await f.runtime.prepare(approved);
  const publication = await f.runtime.publish(
    approved.execution,
    additions,
    "dynamic",
    { title: "dynamic" },
    { value: "present" },
  );
  const original = publication.outcome;
  for (const changed of [{ id: "replacement" }, { revision: "next" }]) {
    vi.mocked(f.control.publication).mockResolvedValue({
      ...original,
      publication: { ...original.publication!, ...changed },
    });
    await expect(publication.observe()).rejects.toMatchObject({
      code: "permission_denied",
    });
    expect(publication.outcome).toBe(original);
  }
  vi.mocked(f.control.publication).mockResolvedValue({ decision: "unknown" });
  expect(await publication.observe()).toBe(original);
  let decisionReads = 0;
  vi.mocked(f.control.withdraw)
    .mockResolvedValueOnce(null as never)
    .mockResolvedValueOnce({ decision: "rejected" })
    .mockResolvedValueOnce({ decision: "unknown" })
    .mockResolvedValueOnce({
      get decision() {
        return ++decisionReads === 1 ? "accepted" : "rejected";
      },
    });
  await expect(publication.withdraw()).rejects.toMatchObject({
    code: "outcome_unknown",
  });
  expect((await publication.withdraw()).decision).toBe("rejected");
  expect((await publication.withdraw()).decision).toBe("unknown");
  expect((await publication.withdraw()).decision).toBe("accepted");
  expect(decisionReads).toBe(1);
  const calls = vi.mocked(f.control.withdraw).mock.calls;
  expect(calls).toHaveLength(4);
  for (const [request] of calls)
    expect(request).toEqual({
      authority,
      publicationId: original.publication!.id,
    });
  expect(
    f.runtime.pendingProofs.find((proof) => proof.scopeKind === "publication")
      ?.publicationId,
  ).toBe(original.publication!.id);
  await f.runtime.close();
});

it.each(["rejected", "unknown"] as const)(
  "preserves the Host's %s publication decision when withdrawal cannot proceed",
  async (decision) => {
    const contributor = defineUnit({
      id: "contributor",
      imports: {},
      exports: { additions },
      setup: () => ({
        additions: contribution({ title: "base" }, { value: "base" }),
      }),
    });
    const f = fixture({ contributor });
    const approved = plan(
      "withdraw-observation",
      unit("contributor", "contributor", [
        { name: "additions", contract: additions.ref },
      ]),
    );
    await f.runtime.prepare(approved);
    vi.mocked(f.control.publish).mockResolvedValueOnce({ decision: "unknown" });
    const publication = await f.runtime.publish(
      approved.execution,
      additions,
      "dynamic",
      { title: "dynamic" },
      { value: "present" },
    );
    vi.mocked(f.control.publication).mockResolvedValueOnce({
      decision,
      problem: "original publication is unavailable",
    });
    const observed = await publication.withdraw();
    expect(observed).toEqual({
      decision,
      problem: "original publication is unavailable",
    });
    expect(observed).toBe(publication.outcome);
    expect(f.control.withdraw).not.toHaveBeenCalled();
    await f.runtime.close();
  },
);

it.each(["accepted", "unknown"] as const)(
  "preserves a rejected publication after an older observation returns %s",
  async (lateDecision) => {
    const contributor = defineUnit({
      id: "contributor",
      imports: {},
      exports: { additions },
      setup: () => ({
        additions: contribution({ title: "base" }, { value: "base" }),
      }),
    });
    const f = fixture({ contributor });
    const approved = plan(
      "a",
      unit("contributor", "contributor", [
        { name: "additions", contract: additions.ref },
      ]),
    );
    await f.runtime.prepare(approved);
    vi.mocked(f.control.publish).mockResolvedValueOnce({ decision: "unknown" });
    const publication = await f.runtime.publish(
      approved.execution,
      additions,
      "dynamic",
      { title: "dynamic" },
      { value: "present" },
    );
    const lateReply = Promise.withResolvers<PublicationResult>();
    vi.mocked(f.control.publication)
      .mockReturnValueOnce(lateReply.promise)
      .mockResolvedValueOnce({ decision: "rejected" });
    const earlierObservation = publication.observe();
    const rejected = await publication.observe();
    expect(rejected.decision).toBe("rejected");
    lateReply.resolve(
      lateDecision === "unknown"
        ? { decision: "unknown" }
        : {
            decision: "accepted",
            publication: {
              id: "unexpected-publication",
              operationId: publication.operationId,
              revision: "1",
              object: publication.object,
            },
          },
    );
    if (lateDecision === "accepted")
      await expect(earlierObservation).rejects.toMatchObject({
        code: "invalid_plan",
      });
    else expect(await earlierObservation).toBe(rejected);
    expect(publication.outcome).toBe(rejected);
    expect(f.control.withdraw).not.toHaveBeenCalled();
    await f.runtime.close();
  },
);

it("seals new Use intervals on channel loss while retaining admitted work through revalidation", async () => {
  const f = fixture({ reader });
  await f.runtime.prepare(
    plan(
      "use-admission",
      unit("reader", "reader", [{ name: "files", contract: files.ref }]),
    ),
  );
  const use = await f.runtime.accept(f.grant("use-admission"));
  const reference = use.objects[0]!;
  const finish = Promise.withResolvers<void>();
  const admitted = use.with(reference, files, async (value, signal) => {
    await finish.promise;
    expect(signal.aborted).toBe(false);
    return value.read();
  });
  f.runtime.disconnect();
  const dispatch = vi.fn();
  expect(() => use.with(reference, files, dispatch)).toThrow(
    "no new framework work",
  );
  expect(dispatch).not.toHaveBeenCalled();
  expect(use.lifetime.closing).toBe(false);
  finish.resolve();
  expect(await admitted).toBe("reader");

  const validated = Promise.withResolvers<ReconnectResult>();
  const replacement: HostControl = {
    ...f.control,
    reconnect: () => validated.promise,
  };
  const reconnecting = f.runtime.reconnect(replacement);
  expect(() => use.with(reference, files, dispatch)).toThrow(
    "no new framework work",
  );
  validated.resolve({
    authority,
    realm,
    mode: "revalidated",
    executions: [
      {
        execution: { id: "use-admission", generation: "1" },
        scopeId: "use-admission",
        scopeGeneration: "1",
      },
    ],
  });
  await reconnecting;
  expect(await use.with(reference, files, (value) => value.read())).toBe(
    "reader",
  );
  await use.close();
  await f.runtime.close();
});

it("redelivers original proof on a replacement channel before the retired send settles", async () => {
  const f = fixture({ reader });
  const execution = await f.runtime.prepare(
    plan(
      "proof-generation",
      unit("reader", "reader", [{ name: "files", contract: files.ref }]),
    ),
  );
  await execution.close();
  const original = f.runtime.pendingProofs[0]!;
  const reply =
    Promise.withResolvers<Awaited<ReturnType<HostControl["prove"]>>>();
  vi.mocked(f.control.prove).mockImplementation(() => reply.promise);
  const retired = f.runtime.flushProofs();
  expect(f.control.prove).toHaveBeenCalledExactlyOnceWith(
    original,
    expect.any(AbortSignal),
  );
  const replacement: HostControl = {
    ...f.control,
    prove: vi.fn(async (proof) => ({
      authority,
      recorded: true,
      closeId: proof.closeId,
    })),
  };
  await f.runtime.reconnect(replacement);
  await retired;
  expect(replacement.prove).toHaveBeenCalledExactlyOnceWith(
    original,
    expect.any(AbortSignal),
  );
  expect(f.runtime.pendingProofs).toEqual([]);
  expect(f.runtime.connection).toBe("connected");
  reply.resolve({
    authority,
    recorded: false,
    closeId: "stale",
  });
  await Promise.resolve();
  expect(f.runtime.pendingProofs).toEqual([]);
  await f.runtime.close();
});

it("cancels only a Runtime close observer while immutable proof delivery remains owned", async () => {
  const f = fixture({ reader });
  await f.runtime.prepare(
    plan(
      "close-observation",
      unit("reader", "reader", [{ name: "files", contract: files.ref }]),
    ),
  );
  const started = Promise.withResolvers<CloseProof>();
  const reply =
    Promise.withResolvers<Awaited<ReturnType<HostControl["prove"]>>>();
  vi.mocked(f.control.prove).mockImplementation((proof) => {
    started.resolve(proof);
    return reply.promise;
  });
  const observer = new AbortController();
  const closing = f.runtime.close(observer.signal);
  const proof = await started.promise;
  expect(Object.isFrozen(proof)).toBe(true);
  expect(Object.isFrozen(proof.instances)).toBe(true);
  expect(() => Object.assign(proof.authority, { epoch: "forged" })).toThrow(
    TypeError,
  );
  const remaining = f.runtime.close();
  observer.abort("observer left");
  await expect(closing).rejects.toBe("observer left");
  expect(f.runtime.pendingProofs).toEqual([proof]);
  expect(f.control.prove).toHaveBeenCalledOnce();
  reply.resolve({
    authority,
    recorded: true,
    closeId: proof.closeId,
  });
  expect((await remaining)[0]!.status).toBe("released");
  expect(f.runtime.pendingProofs).toEqual([]);
  expect(f.control.prove).toHaveBeenCalledOnce();
});

it("completes current proof delivery when a retired channel confirms first", async () => {
  const f = fixture({ reader });
  const execution = await f.runtime.prepare(
    plan(
      "first-ack",
      unit("reader", "reader", [{ name: "files", contract: files.ref }]),
    ),
  );
  await execution.close();
  const proof = f.runtime.pendingProofs[0]!;
  const retiredReply =
    Promise.withResolvers<Awaited<ReturnType<HostControl["prove"]>>>();
  vi.mocked(f.control.prove).mockImplementation(() => retiredReply.promise);
  const retired = f.runtime.flushProofs();
  const currentReply =
    Promise.withResolvers<Awaited<ReturnType<HostControl["prove"]>>>();
  const currentStarted = Promise.withResolvers<void>();
  const replacement: HostControl = {
    ...f.control,
    prove: vi.fn(() => {
      currentStarted.resolve();
      return currentReply.promise;
    }),
  };
  const reconnected = f.runtime.reconnect(replacement);
  await currentStarted.promise;
  retiredReply.resolve({
    authority,
    recorded: true,
    closeId: proof.closeId,
  });
  await Promise.all([retired, reconnected]);
  expect(f.runtime.pendingProofs).toEqual([]);
  currentReply.reject(new Error("late transport failure"));
  await f.runtime.close();
  expect(replacement.prove).toHaveBeenCalledExactlyOnceWith(
    proof,
    expect.any(AbortSignal),
  );
});
